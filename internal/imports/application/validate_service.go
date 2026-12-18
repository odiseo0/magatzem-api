package application

import (
	"context"
	"encoding/json"
	"fmt"
	"net/mail"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	auditrepo "github.com/odiseo0/magatzem-api/internal/audit/repository"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	"github.com/odiseo0/magatzem-api/internal/imports/domain"
	"github.com/odiseo0/magatzem-api/internal/imports/reader"
	"github.com/odiseo0/magatzem-api/internal/imports/repository"
	invdomain "github.com/odiseo0/magatzem-api/internal/inventory/domain"
	mediadomain "github.com/odiseo0/magatzem-api/internal/media/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
	rfiddomain "github.com/odiseo0/magatzem-api/internal/rfid/domain"
)

var (
	currencyCodeRe = regexp.MustCompile(`^[A-Z]{3}$`)
	excelSerialRe  = regexp.MustCompile(`^\d+(?:\.\d+)?$`)
)

// ValidateJob runs a read-only dry-run validation pass across all rows of a staged import job,
// checking formatting rules, intra-file duplicates, and PostgreSQL batch lookups (including batches
// and combined location hierarchy depth <= 64). Never modifies operational tables.
func (s *Service) ValidateJob(
	ctx context.Context,
	principal authdomain.Principal,
	workspaceID, jobID uuid.UUID,
	in ValidateJobInput,
) (JobDetail, error) {
	if err := ensureHumanCaller(principal); err != nil {
		return JobDetail{}, err
	}
	if err := s.ensureCoreDeps(); err != nil {
		return JobDetail{}, err
	}
	if !domain.IsValidUUIDv7(workspaceID) || !domain.IsValidUUIDv7(jobID) {
		return JobDetail{}, fmt.Errorf("%w: workspaceId and jobId must be valid UUIDv7", domain.ErrValidation)
	}

	var job repository.ImportJob
	if err := db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, manageHumanReq); err != nil {
			return err
		}
		var err error
		job, err = s.repo.GetJobByID(ctx, tx, workspaceID, jobID)
		return err
	}); err != nil {
		return JobDetail{}, err
	}

	switch job.Status {
	case domain.JobStatusCommitting, domain.JobStatusCompleted, domain.JobStatusCompletedWithErrors:
		return JobDetail{}, fmt.Errorf("%w: import job %s cannot be re-validated in status %q", domain.ErrConflict, jobID, job.Status)
	}

	opts, err := resolveValidationOptions(job, in)
	if err != nil {
		return JobDetail{}, err
	}

	// Verify storage availability ONLY after live RBAC and option validation.
	if err := s.ensureMediaStorage(); err != nil {
		return JobDetail{}, err
	}

	rawBytes, err := s.downloadImportSource(ctx, workspaceID, job.SourceMediaID)
	if err != nil {
		return JobDetail{}, err
	}

	var sheetName string
	if opts.sheetName != nil {
		sheetName = *opts.sheetName
	}
	var delim string
	if opts.delimiter != nil {
		delim = *opts.delimiter
	}
	maxRows := domain.MaxRowsFor(job.EntityKind, opts.commitPolicy)
	ds, err := reader.Parse(job.FileFormat, rawBytes, reader.ParseOptions{
		SheetName: sheetName,
		HeaderRow: opts.headerRow,
		Delimiter: delim,
		MaxRows:   maxRows,
	})
	if err != nil {
		return JobDetail{}, err
	}
	if len(ds.Rows) == 0 {
		return JobDetail{}, fmt.Errorf("%w: spreadsheet contains no data rows to validate", domain.ErrValidation)
	}

	if err := ensureMappedHeadersExist(opts.mapping, ds.Preview.Headers); err != nil {
		return JobDetail{}, err
	}

	// Fetch workspace timezone and all referenced operational records via single REPEATABLE READ snapshot.
	snap, err := s.loadValidationSnapshot(ctx, workspaceID, job.EntityKind, opts.revMapping, ds.Rows)
	if err != nil {
		return JobDetail{}, err
	}

	now := s.now().UTC()
	stagedRows, failedForReport, validCount, errorCount, err := validateAllRows(
		ctx, workspaceID, job.ID, job.EntityKind, job.FileFormat, opts, ds, snap, now,
	)
	if err != nil {
		return JobDetail{}, err
	}

	var errReportMediaID *uuid.UUID
	if len(failedForReport) > 0 {
		reportBytes, err := reader.GenerateErrorReportXLSX(ds.Preview.Headers, failedForReport)
		if err != nil {
			return JobDetail{}, fmt.Errorf("generate error_report.xlsx: %w", err)
		}
		asset, err := s.mediaStore.StoreServerAsset(
			ctx, workspaceID, principal.UserID,
			mediadomain.PurposeExportReport, excelContentType, reportBytes,
			"import_job.error_report_generated",
		)
		if err != nil {
			return JobDetail{}, fmt.Errorf("upload error_report.xlsx: %w", err)
		}
		errReportMediaID = &asset.ID
	}

	mapBytes, _ := json.Marshal(opts.mapping)
	warnSlice := ds.Preview.Warnings
	if warnSlice == nil {
		warnSlice = []string{}
	}
	warnBytes, _ := json.Marshal(warnSlice)

	var updatedJob repository.ImportJob
	if err := db.WithTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		if _, err := s.authorizer.AuthorizeTx(ctx, tx, principal, workspaceID, manageHumanReq); err != nil {
			return err
		}
		lockedJob, err := s.repo.GetJobForUpdate(ctx, tx, workspaceID, jobID)
		if err != nil {
			return err
		}
		switch lockedJob.Status {
		case domain.JobStatusCommitting, domain.JobStatusCompleted, domain.JobStatusCompletedWithErrors:
			return fmt.Errorf("%w: import job %s transitioned to %q", domain.ErrConflict, jobID, lockedJob.Status)
		}

		if err := s.repo.ReplaceJobRows(ctx, tx, workspaceID, jobID, stagedRows); err != nil {
			return err
		}

		var selSheet *string
		if ds.Preview.SelectedSheet != "" {
			sVal := ds.Preview.SelectedSheet
			selSheet = &sVal
		}
		var selDelim *string
		if ds.Preview.DelimiterUsed != "" {
			dVal := ds.Preview.DelimiterUsed
			selDelim = &dVal
		}
		updatedJob, err = s.repo.UpdateJobValidation(ctx, tx, workspaceID, jobID, repository.JobValidationUpdate{
			SheetName:          selSheet,
			HeaderRow:          ds.Preview.HeaderRow,
			EncodingUsed:       ds.Preview.EncodingUsed,
			DelimiterUsed:      selDelim,
			ImportMode:         opts.importMode,
			CommitPolicy:       opts.commitPolicy,
			DateFormat:         opts.dateFormat,
			DecimalFormat:      opts.decimalFormat,
			MappingJSON:        mapBytes,
			WarningsJSON:       warnBytes,
			ErrorReportMediaID: errReportMediaID,
			Status:             domain.JobStatusValidated,
			TotalRows:          len(stagedRows),
			ValidRows:          validCount,
			ErrorRows:          errorCount,
			CommittedRows:      0,
			SkippedRows:        0,
			UpdatedAt:          now,
		})
		if err != nil {
			return err
		}

		entID := updatedJob.ID
		return s.audit.Record(ctx, tx, auditrepo.Event{
			WorkspaceID: workspaceID,
			ActorUserID: &principal.UserID,
			EventType:   "import_job.validated",
			EntityType:  "import_job",
			EntityID:    &entID,
			Metadata: map[string]any{
				"entityKind":   string(updatedJob.EntityKind),
				"importMode":   string(updatedJob.ImportMode),
				"commitPolicy": string(updatedJob.CommitPolicy),
				"totalRows":    updatedJob.TotalRows,
				"validRows":    updatedJob.ValidRows,
				"errorRows":    updatedJob.ErrorRows,
			},
			OccurredAt: now,
		})
	}); err != nil {
		return JobDetail{}, err
	}

	errRows := make([]repository.ImportJobRow, 0, min(errorCount, 100))
	for _, r := range stagedRows {
		if r.RowStatus == domain.RowStatusError {
			errRows = append(errRows, r)
			if len(errRows) == 100 {
				break
			}
		}
	}
	return JobDetail{Job: updatedJob, ErrorRows: errRows}, nil
}

type validationOptions struct {
	sheetName     *string
	headerRow     int
	delimiter     *string
	importMode    domain.ImportMode
	commitPolicy  domain.CommitPolicy
	dateFormat    domain.DateFormat
	decimalFormat domain.DecimalFormat
	mapping       map[string]string // source header -> target canonical field
	revMapping    map[string]string // target canonical field -> source header
	mappedTargets map[string]bool   // canonical field -> true
	customAttrs   map[string]string // custom_attributes.<key> source header -> <key>
}

func resolveValidationOptions(job repository.ImportJob, in ValidateJobInput) (validationOptions, error) {
	opts := validationOptions{
		sheetName:     job.SheetName,
		headerRow:     job.HeaderRow,
		delimiter:     job.DelimiterUsed,
		importMode:    job.ImportMode,
		commitPolicy:  job.CommitPolicy,
		dateFormat:    job.DateFormat,
		decimalFormat: job.DecimalFormat,
		mappedTargets: make(map[string]bool),
		revMapping:    make(map[string]string),
		customAttrs:   make(map[string]string),
	}
	if in.SheetName != nil {
		trimmed := strings.TrimSpace(*in.SheetName)
		if trimmed == "" {
			opts.sheetName = nil
		} else {
			opts.sheetName = &trimmed
		}
	}
	if in.HeaderRow != nil {
		if *in.HeaderRow < 1 || *in.HeaderRow > 20 {
			return validationOptions{}, fmt.Errorf("%w: headerRow must be between 1 and 20", domain.ErrValidation)
		}
		opts.headerRow = *in.HeaderRow
	}
	if in.Delimiter != nil {
		if *in.Delimiter != "," && *in.Delimiter != ";" && *in.Delimiter != "\t" {
			return validationOptions{}, fmt.Errorf("%w: delimiter must be ',', ';', or '\\t'", domain.ErrValidation)
		}
		d := *in.Delimiter
		opts.delimiter = &d
	}
	if in.ImportMode != nil {
		if !in.ImportMode.Valid() {
			return validationOptions{}, fmt.Errorf("%w: unsupported importMode %q", domain.ErrValidation, *in.ImportMode)
		}
		opts.importMode = *in.ImportMode
	}
	if in.CommitPolicy != nil {
		if !in.CommitPolicy.Valid() {
			return validationOptions{}, fmt.Errorf("%w: unsupported commitPolicy %q", domain.ErrValidation, *in.CommitPolicy)
		}
		opts.commitPolicy = *in.CommitPolicy
	}
	if in.DateFormat != nil {
		if !in.DateFormat.Valid() {
			return validationOptions{}, fmt.Errorf("%w: unsupported dateFormat %q", domain.ErrValidation, *in.DateFormat)
		}
		opts.dateFormat = *in.DateFormat
	}
	if in.DecimalFormat != nil {
		if !in.DecimalFormat.Valid() {
			return validationOptions{}, fmt.Errorf("%w: unsupported decimalFormat %q", domain.ErrValidation, *in.DecimalFormat)
		}
		opts.decimalFormat = *in.DecimalFormat
	}

	if job.EntityKind == domain.EntityInitialStock {
		if opts.importMode != domain.ImportModeCreateOnly {
			return validationOptions{}, fmt.Errorf("%w: initial_stock only supports importMode = 'create_only'", domain.ErrValidation)
		}
		if opts.commitPolicy != domain.PolicyAllOrNothing {
			return validationOptions{}, fmt.Errorf("%w: initial_stock only supports commitPolicy = 'all_or_nothing'", domain.ErrValidation)
		}
	}

	mapping := in.Mapping
	if len(mapping) == 0 && len(job.MappingJSON) > 0 {
		_ = json.Unmarshal(job.MappingJSON, &mapping)
	}
	if len(mapping) == 0 {
		return validationOptions{}, fmt.Errorf("%w: column mapping cannot be empty", domain.ErrValidation)
	}
	if err := validateMappingMap(job.EntityKind, mapping); err != nil {
		return validationOptions{}, err
	}
	opts.mapping = mapping
	for src, tgt := range mapping {
		s := strings.TrimSpace(src)
		t := strings.TrimSpace(tgt)
		opts.mappedTargets[t] = true
		opts.revMapping[t] = s
		if strings.HasPrefix(t, "custom_attributes.") {
			opts.customAttrs[s] = strings.TrimPrefix(t, "custom_attributes.")
		}
	}

	if err := ensureRequiredMappedFields(job.EntityKind, opts.importMode, opts.mappedTargets); err != nil {
		return validationOptions{}, err
	}
	return opts, nil
}

func ensureRequiredMappedFields(entity domain.EntityKind, mode domain.ImportMode, mapped map[string]bool) error {
	req := func(fields ...string) error {
		for _, f := range fields {
			if !mapped[f] {
				return fmt.Errorf("%w: column mapping must include required target %q for %s", domain.ErrValidation, f, entity)
			}
		}
		return nil
	}
	switch entity {
	case domain.EntityLocations:
		if mode == domain.ImportModeCreateOnly {
			return req("code", "name", "location_type")
		}
		return req("code")
	case domain.EntitySuppliers:
		return req("name")
	case domain.EntityItems:
		if mode == domain.ImportModeCreateOnly {
			return req("name", "item_kind", "category", "base_unit")
		}
		if !mapped["sku"] && !mapped["barcode"] {
			return fmt.Errorf("%w: items upsert mapping requires sku or barcode natural key", domain.ErrValidation)
		}
		return nil
	case domain.EntityItemUOMs:
		if !mapped["item_sku"] && !mapped["item_barcode"] {
			return fmt.Errorf("%w: item_uoms mapping requires item_sku or item_barcode", domain.ErrValidation)
		}
		return req("uom_code", "uom_label", "factor_to_base", "usage_role")
	case domain.EntityRFIDTags:
		if mode == domain.ImportModeCreateOnly {
			return req("epc", "tag_type", "target_type")
		}
		return req("epc")
	case domain.EntityInitialStock:
		if !mapped["item_sku"] && !mapped["item_barcode"] {
			return fmt.Errorf("%w: initial_stock mapping requires item_sku or item_barcode", domain.ErrValidation)
		}
		return req("qty")
	default:
		return fmt.Errorf("%w: unsupported entityKind %q", domain.ErrValidation, entity)
	}
}

func ensureMappedHeadersExist(mapping map[string]string, headers []string) error {
	present := make(map[string]bool, len(headers))
	for _, h := range headers {
		present[h] = true
	}
	for src := range mapping {
		if !present[strings.TrimSpace(src)] {
			return fmt.Errorf("%w: mapped source column %q was not found in spreadsheet headers", domain.ErrValidation, src)
		}
	}
	return nil
}

type validationSnapshot struct {
	localToday     time.Time
	locByLowerCode map[string]repository.LocationLookup
	locByID        map[uuid.UUID]repository.LocationLookup
	locByQR        map[string]repository.LocationLookup
	locByEPC       map[string]repository.LocationLookup
	supByLowerName map[string]repository.SupplierLookup
	itemByLowerSKU map[string]repository.ItemLookup
	itemByBarcode  map[string]repository.ItemLookup
	itemByQR       map[string]repository.ItemLookup
	itemByID       map[uuid.UUID]repository.ItemLookup
	uomByItemCode  map[string]repository.ItemUOMLookup // "<itemID>:<lowerCode>"
	uomByBarcode   map[string]repository.ItemUOMLookup
	tagByUpperEPC  map[string]repository.RFIDTagLookup
	tagByUpperTID  map[string]repository.RFIDTagLookup
	batches        []repository.BatchLookup
}

func (s *Service) loadValidationSnapshot(
	ctx context.Context,
	workspaceID uuid.UUID,
	entity domain.EntityKind,
	revMapping map[string]string,
	rows []reader.ParsedRow,
) (*validationSnapshot, error) {
	snap := &validationSnapshot{
		locByLowerCode: make(map[string]repository.LocationLookup),
		locByID:        make(map[uuid.UUID]repository.LocationLookup),
		locByQR:        make(map[string]repository.LocationLookup),
		locByEPC:       make(map[string]repository.LocationLookup),
		supByLowerName: make(map[string]repository.SupplierLookup),
		itemByLowerSKU: make(map[string]repository.ItemLookup),
		itemByBarcode:  make(map[string]repository.ItemLookup),
		itemByQR:       make(map[string]repository.ItemLookup),
		itemByID:       make(map[uuid.UUID]repository.ItemLookup),
		uomByItemCode:  make(map[string]repository.ItemUOMLookup),
		uomByBarcode:   make(map[string]repository.ItemUOMLookup),
		tagByUpperEPC:  make(map[string]repository.RFIDTagLookup),
		tagByUpperTID:  make(map[string]repository.RFIDTagLookup),
	}

	collectField := func(target string, transform func(string) string) []string {
		hdr, ok := revMapping[target]
		if !ok {
			return nil
		}
		seen := make(map[string]struct{})
		var out []string
		for _, r := range rows {
			val := strings.TrimSpace(r.Values[hdr])
			if val == "" {
				continue
			}
			if transform != nil {
				val = transform(val)
			}
			if _, exists := seen[val]; !exists {
				seen[val] = struct{}{}
				out = append(out, val)
			}
		}
		return out
	}

	lowerTrim := func(s string) string { return strings.ToLower(strings.TrimSpace(s)) }
	upperTrim := func(s string) string { return strings.ToUpper(strings.TrimSpace(s)) }

	err := db.WithRepeatableReadTx(ctx, s.pool, func(ctx context.Context, tx db.DBTX) error {
		tzName, err := s.repo.GetWorkspaceTimezone(ctx, tx, workspaceID)
		if err != nil {
			return err
		}
		tz := time.UTC
		if tzName != "" {
			if loaded, err := time.LoadLocation(tzName); err == nil {
				tz = loaded
			}
		}
		nowLocal := s.now().In(tz)
		snap.localToday = time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, time.UTC)

		switch entity {
		case domain.EntityLocations:
			codes := append(collectField("code", lowerTrim), collectField("parent_code", lowerTrim)...)
			locs, err := s.repo.LookupLocationsByKeys(ctx, tx, workspaceID, codes, collectField("qr_token", nil), collectField("rfid_epc", upperTrim))
			if err != nil {
				return err
			}
			indexLocations(snap, locs)

		case domain.EntitySuppliers:
			sups, err := s.repo.LookupSuppliersByLowerNames(ctx, tx, workspaceID, collectField("name", lowerTrim))
			if err != nil {
				return err
			}
			for _, sup := range sups {
				snap.supByLowerName[lowerTrim(sup.Name)] = sup
			}

		case domain.EntityItems:
			items, err := s.repo.LookupItemsByKeys(ctx, tx, workspaceID, collectField("sku", lowerTrim), collectField("barcode", nil), collectField("qr_token", nil), nil)
			if err != nil {
				return err
			}
			indexItems(snap, items)
			sups, err := s.repo.LookupSuppliersByLowerNames(ctx, tx, workspaceID, collectField("preferred_supplier_name", lowerTrim))
			if err != nil {
				return err
			}
			for _, sup := range sups {
				snap.supByLowerName[lowerTrim(sup.Name)] = sup
			}
			locs, err := s.repo.LookupLocationsByKeys(ctx, tx, workspaceID, collectField("default_location_code", lowerTrim), nil, nil)
			if err != nil {
				return err
			}
			indexLocations(snap, locs)

		case domain.EntityItemUOMs:
			items, err := s.repo.LookupItemsByKeys(ctx, tx, workspaceID, collectField("item_sku", lowerTrim), collectField("item_barcode", nil), nil, nil)
			if err != nil {
				return err
			}
			indexItems(snap, items)
			itemIDs := make([]uuid.UUID, 0, len(items))
			for _, it := range items {
				itemIDs = append(itemIDs, it.ID)
			}
			uoms, err := s.repo.LookupItemUOMs(ctx, tx, workspaceID, itemIDs, collectField("uom_code", lowerTrim), collectField("barcode", nil))
			if err != nil {
				return err
			}
			for _, u := range uoms {
				snap.uomByItemCode[u.ItemID.String()+":"+strings.ToLower(strings.TrimSpace(u.UOMCode))] = u
				if u.Barcode != nil {
					snap.uomByBarcode[*u.Barcode] = u
				}
			}

		case domain.EntityRFIDTags:
			tags, err := s.repo.LookupRFIDTagsByEPCOrTID(ctx, tx, workspaceID, collectField("epc", upperTrim), collectField("tid", upperTrim))
			if err != nil {
				return err
			}
			for _, t := range tags {
				snap.tagByUpperEPC[upperTrim(t.EPC)] = t
				if t.TID != nil {
					snap.tagByUpperTID[upperTrim(*t.TID)] = t
				}
			}
			items, err := s.repo.LookupItemsByKeys(ctx, tx, workspaceID, collectField("item_sku", lowerTrim), nil, nil, nil)
			if err != nil {
				return err
			}
			indexItems(snap, items)
			locs, err := s.repo.LookupLocationsByKeys(ctx, tx, workspaceID, collectField("location_code", lowerTrim), nil, nil)
			if err != nil {
				return err
			}
			indexLocations(snap, locs)
			itemIDs := collectItemIDs(items)
			locIDs := collectLocIDs(locs)
			uoms, err := s.repo.LookupItemUOMs(ctx, tx, workspaceID, itemIDs, collectField("uom_code", lowerTrim), nil)
			if err != nil {
				return err
			}
			for _, u := range uoms {
				snap.uomByItemCode[u.ItemID.String()+":"+strings.ToLower(strings.TrimSpace(u.UOMCode))] = u
			}
			batches, err := s.repo.LookupBatches(ctx, tx, workspaceID, itemIDs, locIDs, collectField("batch_code", nil))
			if err != nil {
				return err
			}
			snap.batches = batches

		case domain.EntityInitialStock:
			items, err := s.repo.LookupItemsByKeys(ctx, tx, workspaceID, collectField("item_sku", lowerTrim), collectField("item_barcode", nil), nil, nil)
			if err != nil {
				return err
			}
			indexItems(snap, items)
			locs, err := s.repo.LookupLocationsByKeys(ctx, tx, workspaceID, collectField("location_code", lowerTrim), nil, nil)
			if err != nil {
				return err
			}
			indexLocations(snap, locs)
			itemIDs := collectItemIDs(items)
			locIDs := collectLocIDs(locs)
			var defLocIDs []uuid.UUID
			for _, it := range items {
				if it.DefaultLocationID != nil {
					locIDs = append(locIDs, *it.DefaultLocationID)
					if _, already := snap.locByID[*it.DefaultLocationID]; !already {
						defLocIDs = append(defLocIDs, *it.DefaultLocationID)
					}
				}
			}
			if len(defLocIDs) > 0 {
				defLocs, err := s.repo.LookupLocationsByIDs(ctx, tx, workspaceID, defLocIDs)
				if err != nil {
					return err
				}
				indexLocations(snap, defLocs)
			}
			batches, err := s.repo.LookupBatches(ctx, tx, workspaceID, itemIDs, locIDs, collectField("batch_code", nil))
			if err != nil {
				return err
			}
			snap.batches = batches
		}
		return nil
	})
	return snap, err
}

func indexLocations(snap *validationSnapshot, locs []repository.LocationLookup) {
	for _, l := range locs {
		snap.locByLowerCode[strings.ToLower(strings.TrimSpace(l.Code))] = l
		snap.locByID[l.ID] = l
		snap.locByQR[l.QRToken] = l
		if l.RFIDEPC != nil {
			snap.locByEPC[strings.ToUpper(strings.TrimSpace(*l.RFIDEPC))] = l
		}
	}
}

func indexItems(snap *validationSnapshot, items []repository.ItemLookup) {
	for _, it := range items {
		snap.itemByID[it.ID] = it
		snap.itemByQR[it.QRToken] = it
		if it.SKU != nil {
			snap.itemByLowerSKU[strings.ToLower(strings.TrimSpace(*it.SKU))] = it
		}
		if it.Barcode != nil {
			snap.itemByBarcode[*it.Barcode] = it
		}
	}
}

func collectItemIDs(items []repository.ItemLookup) []uuid.UUID {
	out := make([]uuid.UUID, len(items))
	for i, it := range items {
		out[i] = it.ID
	}
	return out
}

func collectLocIDs(locs []repository.LocationLookup) []uuid.UUID {
	out := make([]uuid.UUID, len(locs))
	for i, l := range locs {
		out[i] = l.ID
	}
	return out
}

func rowVal(r reader.ParsedRow, revMapping map[string]string, target string) (string, bool) {
	hdr, mapped := revMapping[target]
	if !mapped {
		return "", false
	}
	return strings.TrimSpace(r.Values[hdr]), true
}

func parseDateCell(raw string, format domain.DateFormat, fileFormat domain.FileFormat, use1904 bool) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	isExcelSerial := fileFormat == domain.FormatXLSX && excelSerialRe.MatchString(trimmed)
	return domain.ParseCivilDate(trimmed, format, isExcelSerial, use1904)
}

func validateAllRows(
	_ context.Context,
	workspaceID, jobID uuid.UUID,
	entity domain.EntityKind,
	fileFormat domain.FileFormat,
	opts validationOptions,
	ds reader.ParsedDataset,
	snap *validationSnapshot,
	now time.Time,
) (staged []repository.ImportJobRow, failed []reader.FailedRow, validCount, errCount int, err error) {
	staged = make([]repository.ImportJobRow, len(ds.Rows))
	rowErrs := make([][]string, len(ds.Rows))
	natKeys := make([]*string, len(ds.Rows))
	normPayloads := make([]any, len(ds.Rows))

	switch entity {
	case domain.EntityLocations:
		validateLocationRows(ds, opts, snap, natKeys, normPayloads, rowErrs)
	case domain.EntitySuppliers:
		validateSupplierRows(ds, opts, snap, natKeys, normPayloads, rowErrs)
	case domain.EntityItems:
		validateItemRows(ds, fileFormat, opts, snap, natKeys, normPayloads, rowErrs)
	case domain.EntityItemUOMs:
		validateItemUOMRows(ds, opts, snap, natKeys, normPayloads, rowErrs)
	case domain.EntityRFIDTags:
		validateRFIDTagRows(ds, opts, snap, natKeys, normPayloads, rowErrs)
	case domain.EntityInitialStock:
		validateInitialStockRows(ds, fileFormat, opts, snap, natKeys, normPayloads, rowErrs)
	}

	for i, r := range ds.Rows {
		id, err := uuid.NewV7()
		if err != nil {
			return nil, nil, 0, 0, fmt.Errorf("generate import_job_rows.id: %w", err)
		}
		opID, err := uuid.NewV7()
		if err != nil {
			return nil, nil, 0, 0, fmt.Errorf("generate import_job_rows.row_operation_id: %w", err)
		}
		rawBytes, _ := json.Marshal(r.Values)
		errs := rowErrs[i]
		status := domain.RowStatusValid
		var normBytes json.RawMessage
		if len(errs) > 0 {
			status = domain.RowStatusError
			errCount++
			failed = append(failed, reader.FailedRow{
				RowNumber: r.RowNumber,
				RawCells:  r.RawCells,
				Errors:    errs,
			})
		} else {
			validCount++
			if normPayloads[i] != nil {
				normBytes, _ = json.Marshal(normPayloads[i])
			}
		}
		if errs == nil {
			errs = []string{}
		}
		errsBytes, _ := json.Marshal(errs)

		staged[i] = repository.ImportJobRow{
			ID:             id,
			WorkspaceID:    workspaceID,
			ImportJobID:    jobID,
			RowNumber:      r.RowNumber,
			RowOperationID: opID,
			RowStatus:      status,
			NaturalKey:     natKeys[i],
			RawJSON:        rawBytes,
			NormalizedJSON: normBytes,
			ErrorsJSON:     errsBytes,
			CreatedAt:      now,
			UpdatedAt:      now,
		}
	}
	return staged, failed, validCount, errCount, nil
}

func validateLocationRows(ds reader.ParsedDataset, opts validationOptions, snap *validationSnapshot, natKeys []*string, payloads []any, rowErrs [][]string) {
	codeToIdx := make(map[string]int, len(ds.Rows))
	seenQR := make(map[string]int)
	seenEPC := make(map[string]int)
	parsedList := make([]normalizedLocation, len(ds.Rows))

	for i, r := range ds.Rows {
		var errs []string
		rawCode, _ := rowVal(r, opts.revMapping, "code")
		code, err := domain.ValidateIdentifierCode("code", rawCode)
		if err != nil {
			errs = append(errs, err.Error())
		} else if code == "" {
			errs = append(errs, "code is required")
		}
		lowerCode := strings.ToLower(code)
		if code != "" {
			nk := code
			natKeys[i] = &nk
			if prev, dup := codeToIdx[lowerCode]; dup {
				errs = append(errs, fmt.Sprintf("duplicate location code %q (already seen at row %d)", code, ds.Rows[prev].RowNumber))
			} else {
				codeToIdx[lowerCode] = i
			}
		}

		existing, existsInDB := snap.locByLowerCode[lowerCode]
		if existsInDB && opts.importMode == domain.ImportModeCreateOnly {
			errs = append(errs, fmt.Sprintf("location code %q already exists (use importMode='upsert' to update)", code))
		} else if !existsInDB && opts.importMode == domain.ImportModeUpsert && (!opts.mappedTargets["name"] || !opts.mappedTargets["location_type"]) {
			errs = append(errs, "location does not exist in workspace and mapping omits creation fields (name, location_type)")
		}

		nl := normalizedLocation{
			Code:   code,
			Mapped: cloneMappedTargets(opts.mappedTargets),
		}
		if existsInDB {
			id := existing.ID
			nl.ExistingID = &id
		}

		if v, ok := rowVal(r, opts.revMapping, "name"); ok {
			if v == "" && (!existsInDB || opts.importMode == domain.ImportModeCreateOnly) {
				errs = append(errs, "name is required")
			} else if v != "" {
				if domain.IsFormulaError(v) {
					errs = append(errs, fmt.Sprintf("name contains broken Excel formula %q", v))
				} else {
					nl.Name = &v
				}
			}
		}
		if v, ok := rowVal(r, opts.revMapping, "location_type"); ok {
			v = strings.ToLower(v)
			if v == "" && (!existsInDB || opts.importMode == domain.ImportModeCreateOnly) {
				errs = append(errs, "location_type is required")
			} else if v != "" {
				lt := invdomain.LocationType(v)
				if !lt.Valid() {
					errs = append(errs, fmt.Sprintf("invalid location_type %q", v))
				} else {
					nl.LocationType = &v
				}
			}
		}
		if v, ok := rowVal(r, opts.revMapping, "location_role"); ok && v != "" {
			v = strings.ToLower(v)
			lr := invdomain.LocationRole(v)
			if !lr.Valid() {
				errs = append(errs, fmt.Sprintf("invalid location_role %q", v))
			} else {
				nl.LocationRole = &v
			}
		}
		if v, ok := rowVal(r, opts.revMapping, "status"); ok && v != "" {
			v = strings.ToLower(v)
			st := invdomain.RecordStatus(v)
			if !st.Valid() {
				errs = append(errs, fmt.Sprintf("invalid status %q", v))
			} else {
				nl.Status = &v
			}
		}
		if v, ok := rowVal(r, opts.revMapping, "qr_token"); ok && v != "" {
			tok, err := domain.ValidateIdentifierCode("qr_token", v)
			if err != nil {
				errs = append(errs, err.Error())
			} else {
				if prev, dup := seenQR[tok]; dup {
					errs = append(errs, fmt.Sprintf("duplicate qr_token %q (row %d)", tok, ds.Rows[prev].RowNumber))
				} else {
					seenQR[tok] = i
				}
				if dbOwner, ok := snap.locByQR[tok]; ok && (!existsInDB || dbOwner.ID != existing.ID) {
					errs = append(errs, fmt.Sprintf("qr_token %q already belongs to location %q", tok, dbOwner.Code))
				}
				nl.QRToken = &tok
			}
		}
		if v, ok := rowVal(r, opts.revMapping, "rfid_epc"); ok && v != "" {
			epc, err := domain.ValidateIdentifierCode("rfid_epc", v)
			if err != nil {
				errs = append(errs, err.Error())
			} else {
				upperEPC := strings.ToUpper(epc)
				if prev, dup := seenEPC[upperEPC]; dup {
					errs = append(errs, fmt.Sprintf("duplicate rfid_epc %q (row %d)", epc, ds.Rows[prev].RowNumber))
				} else {
					seenEPC[upperEPC] = i
				}
				if dbOwner, ok := snap.locByEPC[upperEPC]; ok && (!existsInDB || dbOwner.ID != existing.ID) {
					errs = append(errs, fmt.Sprintf("rfid_epc %q already belongs to location %q", epc, dbOwner.Code))
				}
				nl.RFIDEPC = &epc
			}
		}
		for _, coord := range []struct {
			key string
			dst **string
		}{{"map_x", &nl.MapX}, {"map_y", &nl.MapY}} {
			if v, ok := rowVal(r, opts.revMapping, coord.key); ok && v != "" {
				parsed, err := invdomain.ParseCoordinate(strings.ReplaceAll(v, ",", "."))
				if err != nil {
					errs = append(errs, fmt.Sprintf("invalid %s coordinate %q", coord.key, v))
				} else {
					*coord.dst = &parsed
				}
			}
		}
		if v, ok := rowVal(r, opts.revMapping, "parent_code"); ok && v != "" {
			pc, err := domain.ValidateIdentifierCode("parent_code", v)
			if err != nil {
				errs = append(errs, err.Error())
			} else {
				nl.ParentCode = &pc
			}
		}

		parsedList[i] = nl
		rowErrs[i] = errs
	}

	// Second pass: resolve parent_code chain across DB + in-file locations, detect cycles & depth > 64.
	for i := range ds.Rows {
		nl := &parsedList[i]
		if nl.ParentCode == nil {
			nl.Depth = 1
			if existing, ok := snap.locByLowerCode[strings.ToLower(nl.Code)]; ok {
				nl.Depth = existing.Depth
			}
			payloads[i] = *nl
			continue
		}
		parentLower := strings.ToLower(*nl.ParentCode)
		if parentLower == strings.ToLower(nl.Code) {
			rowErrs[i] = append(rowErrs[i], "location cannot be its own parent")
			continue
		}

		visited := map[string]bool{strings.ToLower(nl.Code): true}
		curParent := parentLower
		steps := 0
		baseDBDepth := 0
		chainFailed := false
		for curParent != "" {
			if visited[curParent] {
				rowErrs[i] = append(rowErrs[i], fmt.Sprintf("hierarchy cycle detected through parent_code %q", curParent))
				chainFailed = true
				break
			}
			visited[curParent] = true
			steps++
			if steps > domain.MaxLocationDepth {
				rowErrs[i] = append(rowErrs[i], fmt.Sprintf("location hierarchy depth exceeds %d", domain.MaxLocationDepth))
				chainFailed = true
				break
			}
			if fileIdx, inFile := codeToIdx[curParent]; inFile {
				if len(rowErrs[fileIdx]) > 0 {
					rowErrs[i] = append(rowErrs[i], fmt.Sprintf("parent location %q in row %d has validation errors", *nl.ParentCode, ds.Rows[fileIdx].RowNumber))
					chainFailed = true
					break
				}
				if parsedList[fileIdx].ParentCode != nil {
					curParent = strings.ToLower(*parsedList[fileIdx].ParentCode)
					continue
				}
				// Root in-file parent or DB update whose parent is unchanged (empty parent_code preserves DB parent).
				if dbLoc, ok := snap.locByLowerCode[curParent]; ok && parsedList[fileIdx].ParentCode == nil {
					if hasDBAncestor(nl.ExistingID, dbLoc.AncestorIDs) {
						rowErrs[i] = append(rowErrs[i], fmt.Sprintf("hierarchy cycle detected: target parent %q is a descendant of %q in workspace", *nl.ParentCode, nl.Code))
						chainFailed = true
						break
					}
					baseDBDepth = dbLoc.Depth
				} else {
					baseDBDepth = 1
				}
				curParent = ""
			} else if dbLoc, inDB := snap.locByLowerCode[curParent]; inDB {
				// Prevent DB-ancestor reparenting cycle (e.g. A->B->C in DB, file reparents A under C).
				if hasDBAncestor(nl.ExistingID, dbLoc.AncestorIDs) {
					rowErrs[i] = append(rowErrs[i], fmt.Sprintf("hierarchy cycle detected: target parent %q is a descendant of %q in workspace", *nl.ParentCode, nl.Code))
					chainFailed = true
					break
				}
				if steps == 1 {
					pID := dbLoc.ID
					nl.ParentID = &pID
				}
				baseDBDepth = dbLoc.Depth
				curParent = ""
			} else {
				rowErrs[i] = append(rowErrs[i], fmt.Sprintf("parent_code %q does not exist in workspace or file", curParent))
				chainFailed = true
				break
			}
		}
		if !chainFailed {
			totalDepth := baseDBDepth + steps
			if totalDepth > domain.MaxLocationDepth {
				rowErrs[i] = append(rowErrs[i], fmt.Sprintf("combined location hierarchy depth (%d) exceeds maximum of %d", totalDepth, domain.MaxLocationDepth))
			} else {
				nl.Depth = totalDepth
				payloads[i] = *nl
			}
		}
	}
}

func hasDBAncestor(existingID *uuid.UUID, ancestors []uuid.UUID) bool {
	if existingID == nil {
		return false
	}
	for _, ancID := range ancestors {
		if ancID == *existingID {
			return true
		}
	}
	return false
}

func validateSupplierRows(ds reader.ParsedDataset, opts validationOptions, snap *validationSnapshot, natKeys []*string, payloads []any, rowErrs [][]string) {
	seenNames := make(map[string]int, len(ds.Rows))
	for i, r := range ds.Rows {
		var errs []string
		rawName, _ := rowVal(r, opts.revMapping, "name")
		name := strings.TrimSpace(rawName)
		if name == "" {
			errs = append(errs, "supplier name is required")
		} else if domain.IsFormulaError(name) {
			errs = append(errs, fmt.Sprintf("supplier name contains broken formula %q", name))
		}
		lowerName := strings.ToLower(name)
		if name != "" {
			nk := name
			natKeys[i] = &nk
			if prev, dup := seenNames[lowerName]; dup {
				errs = append(errs, fmt.Sprintf("duplicate supplier name %q (row %d)", name, ds.Rows[prev].RowNumber))
			} else {
				seenNames[lowerName] = i
			}
		}

		existing, existsInDB := snap.supByLowerName[lowerName]
		if existsInDB && opts.importMode == domain.ImportModeCreateOnly {
			errs = append(errs, fmt.Sprintf("supplier %q already exists (use importMode='upsert' to update)", name))
		}

		ns := normalizedSupplier{Name: name, Mapped: cloneMappedTargets(opts.mappedTargets)}
		if existsInDB {
			id := existing.ID
			ns.ExistingID = &id
		}
		if v, ok := rowVal(r, opts.revMapping, "phone_code"); ok && v != "" {
			if domain.IsFormulaError(v) {
				errs = append(errs, fmt.Sprintf("phone_code contains broken Excel formula %q", v))
			} else {
				ns.PhoneCode = &v
			}
		}
		if v, ok := rowVal(r, opts.revMapping, "phone"); ok && v != "" {
			if pv, err := domain.ValidateIdentifierCode("phone", v); err != nil {
				errs = append(errs, err.Error())
			} else {
				ns.Phone = &pv
			}
		}
		if v, ok := rowVal(r, opts.revMapping, "email"); ok && v != "" {
			if domain.IsFormulaError(v) {
				errs = append(errs, fmt.Sprintf("email contains broken Excel formula %q", v))
			} else if strings.IndexFunc(v, unicode.IsSpace) >= 0 {
				errs = append(errs, fmt.Sprintf("invalid supplier email %q", v))
			} else if addr, err := mail.ParseAddress(v); err != nil || addr.Address != v {
				errs = append(errs, fmt.Sprintf("invalid supplier email %q", v))
			} else {
				ns.Email = &v
			}
		}
		if v, ok := rowVal(r, opts.revMapping, "avg_lead_time_days"); ok && v != "" {
			days, err := strconv.Atoi(v)
			if err != nil || days < 0 || days > 3650 {
				errs = append(errs, fmt.Sprintf("invalid avg_lead_time_days %q", v))
			} else {
				ns.AvgLeadTimeDays = &days
			}
		}
		if v, ok := rowVal(r, opts.revMapping, "notes"); ok && v != "" {
			if domain.IsFormulaError(v) {
				errs = append(errs, fmt.Sprintf("notes contains broken Excel formula %q", v))
			} else {
				ns.Notes = &v
			}
		}
		if v, ok := rowVal(r, opts.revMapping, "status"); ok && v != "" {
			v = strings.ToLower(v)
			st := invdomain.RecordStatus(v)
			if !st.Valid() {
				errs = append(errs, fmt.Sprintf("invalid status %q", v))
			} else {
				ns.Status = &v
			}
		}

		rowErrs[i] = errs
		if len(errs) == 0 {
			payloads[i] = ns
		}
	}
}

func validateItemRows(ds reader.ParsedDataset, fileFormat domain.FileFormat, opts validationOptions, snap *validationSnapshot, natKeys []*string, payloads []any, rowErrs [][]string) {
	seenSKU := make(map[string]int)
	seenBC := make(map[string]int)
	seenQR := make(map[string]int)

	for i, r := range ds.Rows {
		var errs []string
		ni := normalizedItem{Mapped: cloneMappedTargets(opts.mappedTargets)}

		if v, ok := rowVal(r, opts.revMapping, "sku"); ok && v != "" {
			s, err := domain.ValidateIdentifierCode("sku", v)
			if err != nil {
				errs = append(errs, err.Error())
			} else {
				low := strings.ToLower(s)
				if prev, dup := seenSKU[low]; dup {
					errs = append(errs, fmt.Sprintf("duplicate sku %q (row %d)", s, ds.Rows[prev].RowNumber))
				} else {
					seenSKU[low] = i
				}
				ni.SKU = &s
			}
		}
		if v, ok := rowVal(r, opts.revMapping, "barcode"); ok && v != "" {
			bc, err := domain.ValidateIdentifierCode("barcode", v)
			if err != nil {
				errs = append(errs, err.Error())
			} else {
				if prev, dup := seenBC[bc]; dup {
					errs = append(errs, fmt.Sprintf("duplicate barcode %q (row %d)", bc, ds.Rows[prev].RowNumber))
				} else {
					seenBC[bc] = i
				}
				ni.Barcode = &bc
			}
		}
		if v, ok := rowVal(r, opts.revMapping, "qr_token"); ok && v != "" {
			qr, err := domain.ValidateIdentifierCode("qr_token", v)
			if err != nil {
				errs = append(errs, err.Error())
			} else {
				if prev, dup := seenQR[qr]; dup {
					errs = append(errs, fmt.Sprintf("duplicate qr_token %q (row %d)", qr, ds.Rows[prev].RowNumber))
				} else {
					seenQR[qr] = i
				}
				ni.QRToken = &qr
			}
		}

		// Resolve existing item by SKU first, then Barcode.
		var existing *repository.ItemLookup
		if ni.SKU != nil {
			if ex, ok := snap.itemByLowerSKU[strings.ToLower(*ni.SKU)]; ok {
				existing = &ex
				nk := *ni.SKU
				natKeys[i] = &nk
			}
		}
		if existing == nil && ni.Barcode != nil {
			if ex, ok := snap.itemByBarcode[*ni.Barcode]; ok {
				existing = &ex
			}
		}
		if natKeys[i] == nil {
			if ni.SKU != nil {
				nk := *ni.SKU
				natKeys[i] = &nk
			} else if ni.Barcode != nil {
				nk := *ni.Barcode
				natKeys[i] = &nk
			}
		}

		if existing != nil {
			if opts.importMode == domain.ImportModeCreateOnly {
				errs = append(errs, "item with same sku/barcode already exists (use importMode='upsert')")
			}
			id := existing.ID
			ni.ExistingID = &id
		} else if opts.importMode == domain.ImportModeUpsert && (!opts.mappedTargets["name"] || !opts.mappedTargets["item_kind"] || !opts.mappedTargets["category"] || !opts.mappedTargets["base_unit"]) {
			errs = append(errs, "row key does not exist in workspace and mapping omits creation fields (name, item_kind, category, base_unit)")
		}

		// Verify uniqueness against other existing DB items.
		if ni.SKU != nil {
			if owner, ok := snap.itemByLowerSKU[strings.ToLower(*ni.SKU)]; ok && (existing == nil || owner.ID != existing.ID) {
				errs = append(errs, fmt.Sprintf("sku %q belongs to another item", *ni.SKU))
			}
		}
		if ni.Barcode != nil {
			if owner, ok := snap.itemByBarcode[*ni.Barcode]; ok && (existing == nil || owner.ID != existing.ID) {
				errs = append(errs, fmt.Sprintf("barcode %q belongs to another item", *ni.Barcode))
			}
		}
		if ni.QRToken != nil {
			if owner, ok := snap.itemByQR[*ni.QRToken]; ok && (existing == nil || owner.ID != existing.ID) {
				errs = append(errs, fmt.Sprintf("qr_token %q belongs to another item", *ni.QRToken))
			}
		}

		isCreating := existing == nil
		if v, ok := rowVal(r, opts.revMapping, "name"); ok {
			if v == "" && isCreating {
				errs = append(errs, "name is required")
			} else if v != "" {
				if domain.IsFormulaError(v) {
					errs = append(errs, fmt.Sprintf("name contains broken Excel formula %q", v))
				} else {
					ni.Name = &v
				}
			}
		}
		var effectiveKind string
		if existing != nil {
			effectiveKind = existing.ItemKind
		}
		if v, ok := rowVal(r, opts.revMapping, "item_kind"); ok {
			v = strings.ToLower(v)
			if v == "" && isCreating {
				errs = append(errs, "item_kind is required")
			} else if v != "" {
				ik := invdomain.ItemKind(v)
				if !ik.Valid() {
					errs = append(errs, fmt.Sprintf("invalid item_kind %q", v))
				} else {
					ni.ItemKind = &v
					effectiveKind = v
				}
			}
		}
		if v, ok := rowVal(r, opts.revMapping, "category"); ok {
			if v == "" && isCreating {
				errs = append(errs, "category is required")
			} else if v != "" {
				if domain.IsFormulaError(v) {
					errs = append(errs, fmt.Sprintf("category contains broken Excel formula %q", v))
				} else {
					ni.Category = &v
				}
			}
		}
		if v, ok := rowVal(r, opts.revMapping, "base_unit"); ok {
			v = strings.ToLower(v)
			if v == "" && isCreating {
				errs = append(errs, "base_unit is required")
			} else if v != "" {
				bu := invdomain.BaseUnit(v)
				if !bu.Valid() {
					errs = append(errs, fmt.Sprintf("invalid base_unit %q", v))
				} else {
					ni.BaseUnit = &v
				}
			}
		}
		if v, ok := rowVal(r, opts.revMapping, "pack_size_note"); ok && v != "" {
			if domain.IsFormulaError(v) {
				errs = append(errs, fmt.Sprintf("pack_size_note contains broken Excel formula %q", v))
			} else {
				ni.PackSizeNote = &v
			}
		}
		for _, intField := range []struct {
			key string
			dst **int
		}{{"min_stock", &ni.MinStock}, {"par_level", &ni.ParLevel}, {"safety_stock_days", &ni.SafetyStockDays}} {
			if v, ok := rowVal(r, opts.revMapping, intField.key); ok && v != "" {
				n, err := parseNonNegInt(v)
				if err != nil {
					errs = append(errs, fmt.Sprintf("%s: %v", intField.key, err))
				} else {
					*intField.dst = &n
				}
			}
		}
		effMin := ni.MinStock
		if effMin == nil && existing != nil {
			effMin = existing.MinStock
		}
		effPar := ni.ParLevel
		if effPar == nil && existing != nil {
			effPar = existing.ParLevel
		}
		if effMin != nil && effPar != nil && *effPar < *effMin {
			errs = append(errs, "par_level must be >= min_stock")
		}

		anyMoney := false
		for _, mf := range []struct {
			key string
			dst **string
			pos bool
		}{
			{"ordering_cost", &ni.OrderingCost, false},
			{"holding_cost_annual", &ni.HoldingCostAnnual, true},
			{"last_unit_cost", &ni.LastUnitCost, false},
			{"last_sale_price", &ni.LastSalePrice, false},
		} {
			if v, ok := rowVal(r, opts.revMapping, mf.key); ok && v != "" {
				dec, err := domain.ParseMoneyToDecimalString(v, opts.decimalFormat)
				if err != nil {
					errs = append(errs, fmt.Sprintf("%s: %v", mf.key, err))
				} else if mf.pos && (dec == "0.00") {
					errs = append(errs, fmt.Sprintf("%s must be > 0", mf.key))
				} else {
					*mf.dst = &dec
					anyMoney = true
				}
			}
		}
		if v, ok := rowVal(r, opts.revMapping, "currency"); ok && v != "" {
			c := strings.ToUpper(v)
			if !currencyCodeRe.MatchString(c) {
				errs = append(errs, fmt.Sprintf("invalid ISO-4217 currency %q", v))
			} else if !anyMoney && isCreating {
				errs = append(errs, "currency cannot be set without at least one monetary amount")
			} else {
				ni.Currency = &c
			}
		} else if anyMoney && (existing == nil || existing.Currency == nil) {
			errs = append(errs, "currency (3-letter ISO code) is required when monetary amounts are provided")
		}

		if v, ok := rowVal(r, opts.revMapping, "preferred_supplier_name"); ok && v != "" {
			if domain.IsFormulaError(v) {
				errs = append(errs, fmt.Sprintf("preferred_supplier_name contains broken Excel formula %q", v))
			} else if sup, ok := snap.supByLowerName[strings.ToLower(v)]; !ok {
				errs = append(errs, fmt.Sprintf("preferred_supplier_name %q not found in workspace", v))
			} else if sup.Status != "active" {
				errs = append(errs, fmt.Sprintf("preferred_supplier_name %q is inactive", v))
			} else {
				id := sup.ID
				ni.PreferredSupplierID = &id
			}
		}
		if v, ok := rowVal(r, opts.revMapping, "default_location_code"); ok && v != "" {
			if lc, err := domain.ValidateIdentifierCode("default_location_code", v); err != nil {
				errs = append(errs, err.Error())
			} else if loc, ok := snap.locByLowerCode[strings.ToLower(lc)]; !ok {
				errs = append(errs, fmt.Sprintf("default_location_code %q not found in workspace", lc))
			} else if loc.Status != "active" {
				errs = append(errs, fmt.Sprintf("default_location_code %q is inactive", lc))
			} else {
				id := loc.ID
				ni.DefaultLocationID = &id
			}
		}

		if v, ok := rowVal(r, opts.revMapping, "asset_status"); ok && v != "" {
			v = strings.ToLower(v)
			as := invdomain.AssetStatus(v)
			if !as.Valid() {
				errs = append(errs, fmt.Sprintf("invalid asset_status %q", v))
			} else if effectiveKind != string(invdomain.ItemKindReusableAsset) {
				errs = append(errs, "asset_status is only valid for reusable_asset items")
			} else {
				ni.AssetStatus = &v
			}
		} else if isCreating && effectiveKind == string(invdomain.ItemKindReusableAsset) {
			errs = append(errs, "asset_status is required when creating a reusable_asset item")
		}
		if v, ok := rowVal(r, opts.revMapping, "maintenance_notes"); ok && v != "" {
			if domain.IsFormulaError(v) {
				errs = append(errs, fmt.Sprintf("maintenance_notes contains broken Excel formula %q", v))
			} else if effectiveKind != string(invdomain.ItemKindReusableAsset) {
				errs = append(errs, "maintenance_notes is only valid for reusable_asset items")
			} else {
				ni.MaintenanceNotes = &v
			}
		}
		if v, ok := rowVal(r, opts.revMapping, "next_maintenance_date"); ok && v != "" {
			if effectiveKind != string(invdomain.ItemKindReusableAsset) {
				errs = append(errs, "next_maintenance_date is only valid for reusable_asset items")
			} else {
				d, err := parseDateCell(v, opts.dateFormat, fileFormat, ds.Preview.Date1904)
				if err != nil {
					errs = append(errs, fmt.Sprintf("next_maintenance_date: %v", err))
				} else {
					ni.NextMaintenanceDate = &d
				}
			}
		}
		if v, ok := rowVal(r, opts.revMapping, "notes"); ok && v != "" {
			if domain.IsFormulaError(v) {
				errs = append(errs, fmt.Sprintf("notes contains broken Excel formula %q", v))
			} else {
				ni.Notes = &v
			}
		}
		if v, ok := rowVal(r, opts.revMapping, "status"); ok && v != "" {
			v = strings.ToLower(v)
			st := invdomain.RecordStatus(v)
			if !st.Valid() {
				errs = append(errs, fmt.Sprintf("invalid status %q", v))
			} else {
				ni.Status = &v
			}
		}
		if len(opts.customAttrs) > 0 {
			attrs := make(map[string]any)
			for srcHdr, attrKey := range opts.customAttrs {
				if val := strings.TrimSpace(r.Values[srcHdr]); val != "" {
					if domain.IsFormulaError(val) {
						errs = append(errs, fmt.Sprintf("custom attribute %q contains broken formula %q", attrKey, val))
					} else {
						attrs[attrKey] = val
					}
				}
			}
			if len(attrs) > 0 {
				ni.CustomAttributes = attrs
			}
		}

		rowErrs[i] = errs
		if len(errs) == 0 {
			payloads[i] = ni
		}
	}
}

func validateItemUOMRows(ds reader.ParsedDataset, opts validationOptions, snap *validationSnapshot, natKeys []*string, payloads []any, rowErrs [][]string) {
	seenPair := make(map[string]int)
	seenBC := make(map[string]int)

	for i, r := range ds.Rows {
		var errs []string
		item, keyDesc, err := resolveItemFromRow(r, opts.revMapping, snap)
		if err != nil {
			errs = append(errs, err.Error())
		}

		rawCode, _ := rowVal(r, opts.revMapping, "uom_code")
		uomCode, err := domain.ValidateIdentifierCode("uom_code", rawCode)
		if err != nil {
			errs = append(errs, err.Error())
		} else if uomCode == "" {
			errs = append(errs, "uom_code is required")
		}
		if keyDesc != "" && uomCode != "" {
			nk := keyDesc + ":" + uomCode
			natKeys[i] = &nk
		}

		var existingUOM *repository.ItemUOMLookup
		if item != nil && uomCode != "" {
			pairKey := item.ID.String() + ":" + strings.ToLower(uomCode)
			if prev, dup := seenPair[pairKey]; dup {
				errs = append(errs, fmt.Sprintf("duplicate (item, uom_code=%q) at row %d", uomCode, ds.Rows[prev].RowNumber))
			} else {
				seenPair[pairKey] = i
			}
			if ex, ok := snap.uomByItemCode[pairKey]; ok {
				existingUOM = &ex
				if opts.importMode == domain.ImportModeCreateOnly {
					errs = append(errs, fmt.Sprintf("uom_code %q already exists for item %s", uomCode, keyDesc))
				}
			}
		}

		uomLabel, _ := rowVal(r, opts.revMapping, "uom_label")
		if uomLabel == "" {
			errs = append(errs, "uom_label is required")
		} else if domain.IsFormulaError(uomLabel) {
			errs = append(errs, fmt.Sprintf("uom_label contains broken Excel formula %q", uomLabel))
		}
		rawFactor, _ := rowVal(r, opts.revMapping, "factor_to_base")
		factor, err := parsePositiveInt(rawFactor)
		if err != nil {
			errs = append(errs, fmt.Sprintf("factor_to_base: %v", err))
		}
		rawRole, _ := rowVal(r, opts.revMapping, "usage_role")
		role := strings.ToLower(rawRole)
		if !invdomain.UOMUsageRole(role).Valid() {
			errs = append(errs, fmt.Sprintf("invalid usage_role %q (want purchase, storage, or dispatch)", rawRole))
		}

		var bcPtr *string
		if rawBC, ok := rowVal(r, opts.revMapping, "barcode"); ok && rawBC != "" {
			bc, err := domain.ValidateIdentifierCode("barcode", rawBC)
			if err != nil {
				errs = append(errs, err.Error())
			} else {
				if prev, dup := seenBC[bc]; dup {
					errs = append(errs, fmt.Sprintf("duplicate UOM barcode %q (row %d)", bc, ds.Rows[prev].RowNumber))
				} else {
					seenBC[bc] = i
				}
				if dbOwner, ok := snap.uomByBarcode[bc]; ok && (existingUOM == nil || dbOwner.ID != existingUOM.ID) {
					errs = append(errs, fmt.Sprintf("UOM barcode %q already belongs to another item UOM", bc))
				}
				bcPtr = &bc
			}
		}

		rowErrs[i] = errs
		if len(errs) == 0 && item != nil {
			nu := normalizedItemUOM{
				ItemID:       item.ID,
				UOMCode:      uomCode,
				UOMLabel:     uomLabel,
				FactorToBase: factor,
				Barcode:      bcPtr,
				UsageRole:    role,
				Mapped:       cloneMappedTargets(opts.mappedTargets),
			}
			if existingUOM != nil {
				id := existingUOM.ID
				nu.ExistingID = &id
			}
			payloads[i] = nu
		}
	}
}

func validateRFIDTagRows(ds reader.ParsedDataset, opts validationOptions, snap *validationSnapshot, natKeys []*string, payloads []any, rowErrs [][]string) {
	seenEPC := make(map[string]int)
	seenTID := make(map[string]int)

	for i, r := range ds.Rows {
		var errs []string
		rawEPC, _ := rowVal(r, opts.revMapping, "epc")
		epc, err := domain.ValidateIdentifierCode("epc", rawEPC)
		if err != nil {
			errs = append(errs, err.Error())
		} else if epc == "" {
			errs = append(errs, "epc is required")
		}
		upperEPC := strings.ToUpper(epc)
		if epc != "" {
			nk := upperEPC
			natKeys[i] = &nk
			if prev, dup := seenEPC[upperEPC]; dup {
				errs = append(errs, fmt.Sprintf("duplicate epc %q (row %d)", upperEPC, ds.Rows[prev].RowNumber))
			} else {
				seenEPC[upperEPC] = i
			}
		}

		existing, existsInDB := snap.tagByUpperEPC[upperEPC]
		if existsInDB && opts.importMode == domain.ImportModeCreateOnly {
			errs = append(errs, fmt.Sprintf("RFID tag epc %q already exists", upperEPC))
		} else if !existsInDB && opts.importMode == domain.ImportModeUpsert && (!opts.mappedTargets["tag_type"] || !opts.mappedTargets["target_type"]) {
			errs = append(errs, "RFID tag does not exist in workspace and mapping omits creation fields (tag_type, target_type)")
		}

		nt := normalizedRFIDTag{EPC: upperEPC, Mapped: cloneMappedTargets(opts.mappedTargets)}
		if existsInDB {
			id := existing.ID
			nt.ExistingID = &id
		}

		if v, ok := rowVal(r, opts.revMapping, "tid"); ok && v != "" {
			tid, err := domain.ValidateIdentifierCode("tid", v)
			if err != nil {
				errs = append(errs, err.Error())
			} else {
				upperTID := strings.ToUpper(tid)
				if prev, dup := seenTID[upperTID]; dup {
					errs = append(errs, fmt.Sprintf("duplicate tid %q (row %d)", upperTID, ds.Rows[prev].RowNumber))
				} else {
					seenTID[upperTID] = i
				}
				if dbOwner, ok := snap.tagByUpperTID[upperTID]; ok && (!existsInDB || dbOwner.ID != existing.ID) {
					errs = append(errs, fmt.Sprintf("tid %q already assigned to another RFID tag", upperTID))
				}
				nt.TID = &upperTID
			}
		}
		if v, ok := rowVal(r, opts.revMapping, "tag_type"); ok {
			v = strings.ToLower(v)
			if v == "" && !existsInDB {
				errs = append(errs, "tag_type is required")
			} else if v != "" {
				if !rfiddomain.TagType(v).Valid() {
					errs = append(errs, fmt.Sprintf("invalid tag_type %q", v))
				} else {
					nt.TagType = &v
				}
			}
		}
		var effectiveTarget string
		if existsInDB {
			effectiveTarget = existing.TargetType
		}
		if v, ok := rowVal(r, opts.revMapping, "target_type"); ok {
			v = strings.ToLower(v)
			if v == "" && !existsInDB {
				errs = append(errs, "target_type is required")
			} else if v != "" {
				if !rfiddomain.TargetType(v).Valid() {
					errs = append(errs, fmt.Sprintf("invalid target_type %q", v))
				} else {
					nt.TargetType = &v
					effectiveTarget = v
				}
			}
		}
		if v, ok := rowVal(r, opts.revMapping, "status"); ok && v != "" {
			v = strings.ToLower(v)
			if !rfiddomain.TagStatus(v).Valid() {
				errs = append(errs, fmt.Sprintf("invalid tag status %q", v))
			} else {
				nt.Status = &v
			}
		}

		// Resolve target foreign keys with identifier format validation.
		if rawSKU, ok := rowVal(r, opts.revMapping, "item_sku"); ok && rawSKU != "" {
			if sku, err := domain.ValidateIdentifierCode("item_sku", rawSKU); err != nil {
				errs = append(errs, err.Error())
			} else if it, found := snap.itemByLowerSKU[strings.ToLower(sku)]; !found {
				errs = append(errs, fmt.Sprintf("item_sku %q not found", sku))
			} else {
				id := it.ID
				nt.ItemID = &id
			}
		}
		if rawLoc, ok := rowVal(r, opts.revMapping, "location_code"); ok && rawLoc != "" {
			if locCode, err := domain.ValidateIdentifierCode("location_code", rawLoc); err != nil {
				errs = append(errs, err.Error())
			} else if l, found := snap.locByLowerCode[strings.ToLower(locCode)]; !found {
				errs = append(errs, fmt.Sprintf("location_code %q not found", locCode))
			} else {
				id := l.ID
				nt.LocationID = &id
			}
		}
		if rawUOM, ok := rowVal(r, opts.revMapping, "uom_code"); ok && rawUOM != "" {
			if uomCode, err := domain.ValidateIdentifierCode("uom_code", rawUOM); err != nil {
				errs = append(errs, err.Error())
			} else if nt.ItemID == nil {
				errs = append(errs, "item_sku is required when uom_code is specified")
			} else if u, found := snap.uomByItemCode[nt.ItemID.String()+":"+strings.ToLower(uomCode)]; !found {
				errs = append(errs, fmt.Sprintf("uom_code %q not found on item", uomCode))
			} else {
				id := u.ID
				nt.ItemUOMID = &id
			}
		}
		if rawBatch, ok := rowVal(r, opts.revMapping, "batch_code"); ok && rawBatch != "" {
			if batchCode, err := domain.ValidateIdentifierCode("batch_code", rawBatch); err != nil {
				errs = append(errs, err.Error())
			} else if nt.ItemID == nil || nt.LocationID == nil {
				errs = append(errs, "item_sku and location_code are required to resolve batch_code")
			} else {
				var matchedID *uuid.UUID
				for _, b := range snap.batches {
					if b.ItemID == *nt.ItemID && b.LocationID == *nt.LocationID && b.BatchCode == batchCode {
						id := b.ID
						matchedID = &id
						break
					}
				}
				if matchedID == nil {
					errs = append(errs, fmt.Sprintf("batch_code %q not found for item and location", batchCode))
				} else {
					nt.BatchID = matchedID
				}
			}
		}

		// Validate target coherence matching ck_mag_rfid_target when creating, changing target_type, or supplying target FKs.
		if !existsInDB || nt.TargetType != nil || nt.ItemID != nil || nt.ItemUOMID != nil || nt.BatchID != nil || nt.LocationID != nil {
			switch rfiddomain.TargetType(effectiveTarget) {
			case rfiddomain.TargetItemUnit, rfiddomain.TargetReusableAsset:
				if nt.ItemID == nil {
					errs = append(errs, fmt.Sprintf("item_sku is required for target_type %q", effectiveTarget))
				}
			case rfiddomain.TargetItemUOMPack:
				if nt.ItemID == nil || nt.ItemUOMID == nil {
					errs = append(errs, "item_sku and uom_code are required for target_type 'item_uom_pack'")
				}
			case rfiddomain.TargetBatch:
				if nt.ItemID == nil || nt.BatchID == nil {
					errs = append(errs, "item_sku, location_code, and batch_code are required for target_type 'batch'")
				}
			case rfiddomain.TargetLocation:
				if nt.LocationID == nil {
					errs = append(errs, "location_code is required for target_type 'location'")
				}
			}
		}

		rowErrs[i] = errs
		if len(errs) == 0 {
			payloads[i] = nt
		}
	}
}

func validateInitialStockRows(ds reader.ParsedDataset, fileFormat domain.FileFormat, opts validationOptions, snap *validationSnapshot, natKeys []*string, payloads []any, rowErrs [][]string) {
	seenComposite := make(map[string]int)
	for i, r := range ds.Rows {
		var errs []string
		item, keyDesc, err := resolveItemFromRow(r, opts.revMapping, snap)
		if err != nil {
			errs = append(errs, err.Error())
		} else if item.Status != "active" {
			errs = append(errs, fmt.Sprintf("item %q is inactive", keyDesc))
		}

		var locID uuid.UUID
		var locKey string
		if rawLoc, ok := rowVal(r, opts.revMapping, "location_code"); ok && rawLoc != "" {
			if lc, err := domain.ValidateIdentifierCode("location_code", rawLoc); err != nil {
				errs = append(errs, err.Error())
			} else if l, found := snap.locByLowerCode[strings.ToLower(lc)]; !found {
				errs = append(errs, fmt.Sprintf("location_code %q not found in workspace", lc))
			} else if l.Status != "active" {
				errs = append(errs, fmt.Sprintf("location_code %q is inactive", lc))
			} else {
				locID = l.ID
				locKey = l.Code
			}
		} else if item != nil && item.DefaultLocationID != nil {
			if defLoc, found := snap.locByID[*item.DefaultLocationID]; !found {
				errs = append(errs, "item default location not found in workspace")
			} else if defLoc.Status != "active" {
				errs = append(errs, fmt.Sprintf("item default location %q is inactive", defLoc.Code))
			} else {
				locID = *item.DefaultLocationID
				locKey = defLoc.Code
			}
		} else {
			errs = append(errs, "location_code is required (item has no defaultLocationId)")
		}

		rawQty, _ := rowVal(r, opts.revMapping, "qty")
		qty, err := parsePositiveInt(rawQty)
		if err != nil {
			errs = append(errs, fmt.Sprintf("qty: %v", err))
		}

		var batchCodePtr, expiresAtPtr *string
		rawBatch, _ := rowVal(r, opts.revMapping, "batch_code")
		rawExp, _ := rowVal(r, opts.revMapping, "expires_at")
		if rawBatch != "" {
			bc, err := domain.ValidateIdentifierCode("batch_code", rawBatch)
			if err != nil {
				errs = append(errs, err.Error())
			} else {
				batchCodePtr = &bc
			}
		}
		if rawExp != "" {
			expStr, err := parseDateCell(rawExp, opts.dateFormat, fileFormat, ds.Preview.Date1904)
			if err != nil {
				errs = append(errs, fmt.Sprintf("expires_at: %v", err))
			} else {
				expiresAtPtr = &expStr
			}
		}

		if item != nil {
			if item.ItemKind == string(invdomain.ItemKindExpirableConsumable) {
				if batchCodePtr == nil || expiresAtPtr == nil {
					errs = append(errs, "expirable_consumable items require both batch_code and expires_at")
				} else {
					expTime, _ := time.Parse("2006-01-02", *expiresAtPtr)
					if expTime.Before(snap.localToday) {
						errs = append(errs, fmt.Sprintf("batch %q expires_at (%s) is already expired relative to workspace date %s", *batchCodePtr, *expiresAtPtr, snap.localToday.Format("2006-01-02")))
					}
					if locID != uuid.Nil {
						for _, b := range snap.batches {
							if b.ItemID == item.ID && b.LocationID == locID && b.BatchCode == *batchCodePtr &&
								b.ExpiresAt.Format("2006-01-02") == *expiresAtPtr && b.Status == string(invdomain.BatchStatusQuarantined) {
								errs = append(errs, fmt.Sprintf("existing batch %q (%s) is quarantined", *batchCodePtr, *expiresAtPtr))
							}
						}
					}
				}
			} else if batchCodePtr != nil || expiresAtPtr != nil {
				errs = append(errs, fmt.Sprintf("batch_code and expires_at are not allowed for %s items", item.ItemKind))
			}
		}

		var unitCostPtr, currencyPtr *string
		if rawCost, ok := rowVal(r, opts.revMapping, "unit_cost"); ok && rawCost != "" {
			dec, err := domain.ParseMoneyToDecimalString(rawCost, opts.decimalFormat)
			if err != nil {
				errs = append(errs, fmt.Sprintf("unit_cost: %v", err))
			} else {
				unitCostPtr = &dec
			}
		}
		if rawCurr, ok := rowVal(r, opts.revMapping, "currency"); ok && rawCurr != "" {
			c := strings.ToUpper(rawCurr)
			if !currencyCodeRe.MatchString(c) {
				errs = append(errs, fmt.Sprintf("invalid currency %q", rawCurr))
			} else {
				currencyPtr = &c
			}
		}
		if (unitCostPtr != nil) != (currencyPtr != nil) {
			errs = append(errs, "unit_cost and currency must be provided together")
		}

		var notesPtr *string
		if rawNotes, ok := rowVal(r, opts.revMapping, "notes"); ok && rawNotes != "" {
			if domain.IsFormulaError(rawNotes) {
				errs = append(errs, fmt.Sprintf("notes contains broken Excel formula %q", rawNotes))
			} else {
				notesPtr = &rawNotes
			}
		}

		if item != nil && locID != uuid.Nil {
			comp := item.ID.String() + "|" + locID.String()
			if batchCodePtr != nil {
				comp += "|" + *batchCodePtr
			}
			if expiresAtPtr != nil {
				comp += "|" + *expiresAtPtr
			}
			nk := keyDesc + "@" + locKey
			natKeys[i] = &nk
			if prev, dup := seenComposite[comp]; dup {
				errs = append(errs, fmt.Sprintf("duplicate initial_stock target (item/location/batch) already listed at row %d", ds.Rows[prev].RowNumber))
			} else {
				seenComposite[comp] = i
			}
		}

		rowErrs[i] = errs
		if len(errs) == 0 && item != nil {
			payloads[i] = normalizedInitialStock{
				ItemID:     item.ID,
				LocationID: locID,
				Qty:        qty,
				BatchCode:  batchCodePtr,
				ExpiresAt:  expiresAtPtr,
				UnitCost:   unitCostPtr,
				Currency:   currencyPtr,
				Notes:      notesPtr,
			}
		}
	}
}

func resolveItemFromRow(r reader.ParsedRow, revMapping map[string]string, snap *validationSnapshot) (*repository.ItemLookup, string, error) {
	if rawSKU, ok := rowVal(r, revMapping, "item_sku"); ok && rawSKU != "" {
		sku, err := domain.ValidateIdentifierCode("item_sku", rawSKU)
		if err != nil {
			return nil, "", err
		}
		if it, found := snap.itemByLowerSKU[strings.ToLower(sku)]; found {
			return &it, sku, nil
		}
		return nil, sku, fmt.Errorf("item_sku %q not found in workspace", sku)
	}
	if rawBC, ok := rowVal(r, revMapping, "item_barcode"); ok && rawBC != "" {
		bc, err := domain.ValidateIdentifierCode("item_barcode", rawBC)
		if err != nil {
			return nil, "", err
		}
		if it, found := snap.itemByBarcode[bc]; found {
			return &it, bc, nil
		}
		return nil, bc, fmt.Errorf("item_barcode %q not found in workspace", bc)
	}
	return nil, "", fmt.Errorf("item_sku or item_barcode is required")
}

func parsePositiveInt(raw string) (int, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, fmt.Errorf("value is required")
	}
	if domain.IsFormulaError(s) {
		return 0, fmt.Errorf("broken formula %q", s)
	}
	if strings.ContainsAny(s, "eE.,") {
		return 0, fmt.Errorf("%q must be a positive integer without decimals or scientific notation", raw)
	}
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 || n > domain.MaxInt32Qty {
		return 0, fmt.Errorf("%q must be a positive integer <= %d", raw, domain.MaxInt32Qty)
	}
	return n, nil
}

func parseNonNegInt(raw string) (int, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, fmt.Errorf("value is required")
	}
	if domain.IsFormulaError(s) {
		return 0, fmt.Errorf("broken formula %q", s)
	}
	if strings.ContainsAny(s, "eE.,") {
		return 0, fmt.Errorf("%q must be a non-negative integer", raw)
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 || n > domain.MaxInt32Qty {
		return 0, fmt.Errorf("%q must be an integer between 0 and %d", raw, domain.MaxInt32Qty)
	}
	return n, nil
}

func cloneMappedTargets(m map[string]bool) map[string]bool {
	out := make(map[string]bool, len(m))
	for k, v := range m {
		if v {
			out[k] = true
		}
	}
	return out
}
