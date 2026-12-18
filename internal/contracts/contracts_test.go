package contracts

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"
	analyticsdomain "github.com/odiseo0/magatzem-api/internal/analytics/domain"
	analyticshttp "github.com/odiseo0/magatzem-api/internal/analytics/http"
	authhttp "github.com/odiseo0/magatzem-api/internal/auth/http"
	exportsdomain "github.com/odiseo0/magatzem-api/internal/exports/domain"
	exportshttp "github.com/odiseo0/magatzem-api/internal/exports/http"
	importsdomain "github.com/odiseo0/magatzem-api/internal/imports/domain"
	importshttp "github.com/odiseo0/magatzem-api/internal/imports/http"
	invdomain "github.com/odiseo0/magatzem-api/internal/inventory/domain"
	invhttp "github.com/odiseo0/magatzem-api/internal/inventory/http"
	mediadomain "github.com/odiseo0/magatzem-api/internal/media/domain"
	mediahttp "github.com/odiseo0/magatzem-api/internal/media/http"
	"github.com/odiseo0/magatzem-api/internal/platform/httputil"
	rfiddomain "github.com/odiseo0/magatzem-api/internal/rfid/domain"
	rfidhttp "github.com/odiseo0/magatzem-api/internal/rfid/http"
	syncdomain "github.com/odiseo0/magatzem-api/internal/sync/domain"
	synchttp "github.com/odiseo0/magatzem-api/internal/sync/http"
	wshttp "github.com/odiseo0/magatzem-api/internal/workspaces/http"
)

func TestArtifactsDeterministicAndValidJSON(t *testing.T) {
	first, err := Artifacts()
	if err != nil {
		t.Fatalf("first Artifacts(): %v", err)
	}
	second, err := Artifacts()
	if err != nil {
		t.Fatalf("second Artifacts(): %v", err)
	}
	if len(first) != 4 || len(first) != len(second) {
		t.Fatalf("expected 4 deterministic artifacts, got %d and %d", len(first), len(second))
	}

	forbiddenSubstrings := []string{"sqlite", "magatzem-ui", "magatzem-storage", "gpui", "crates/"}
	for i := range first {
		if first[i].Name != second[i].Name {
			t.Fatalf("artifact order drift: %q vs %q", first[i].Name, second[i].Name)
		}
		if !bytes.Equal(first[i].Data, second[i].Data) {
			t.Fatalf("artifact %s is non-deterministic across runs", first[i].Name)
		}
		if len(first[i].Data) == 0 || first[i].Data[len(first[i].Data)-1] != '\n' {
			t.Fatalf("artifact %s must end with a trailing LF newline", first[i].Name)
		}
		if bytes.ContainsRune(first[i].Data, '\r') {
			t.Fatalf("artifact %s must use LF line endings only", first[i].Name)
		}
		if !json.Valid(first[i].Data) {
			t.Fatalf("artifact %s is not valid JSON", first[i].Name)
		}
		lower := strings.ToLower(string(first[i].Data))
		for _, bad := range forbiddenSubstrings {
			if strings.Contains(lower, bad) {
				t.Fatalf("artifact %s contains forbidden client reference %q", first[i].Name, bad)
			}
		}
	}
}

func TestErrorCodesCatalogMatchesRuntime(t *testing.T) {
	cat := BuildErrorCodesCatalog()
	expectedCodes := []string{
		httputil.CodeValidationError,
		httputil.CodeUnauthorized,
		httputil.CodeForbiddenPermission,
		httputil.CodeNotFound,
		httputil.CodeVersionConflict,
		httputil.CodeInsufficientStock,
		httputil.CodeExpiredBatchBlocked,
		httputil.CodeQuarantinedBatchBlocked,
		httputil.CodeBatchRequiredPositiveAdjust,
		httputil.CodeDuplicateEPC,
		httputil.CodeUnknownRFIDTag,
		httputil.CodeMediaNotConfirmed,
	}
	if len(cat.Codes) != len(expectedCodes) {
		t.Fatalf("len(Codes)=%d, want %d", len(cat.Codes), len(expectedCodes))
	}
	for i, want := range expectedCodes {
		if cat.Codes[i].Code != want {
			t.Fatalf("Codes[%d].Code=%q, want %q", i, cat.Codes[i].Code, want)
		}
		if len(cat.Codes[i].HTTPStatuses) == 0 {
			t.Fatalf("Codes[%d] missing HTTP statuses", i)
		}
	}
	if cat.FallbackCode.Code != httputil.CodeInternalError {
		t.Fatalf("FallbackCode=%q, want %q", cat.FallbackCode.Code, httputil.CodeInternalError)
	}

	defs := BuildSchemasDefs()
	if _, ok := defs["ErrorEnvelope"]; !ok {
		t.Fatal("schemas missing ErrorEnvelope referenced by error-codes.json")
	}
}

func TestSyncOperationsCatalogMatchesRuntime(t *testing.T) {
	cat := BuildSyncOperationsCatalog()
	if len(cat.Operations) != 24 {
		t.Fatalf("len(Operations)=%d, want 24", len(cat.Operations))
	}
	defs := BuildSchemasDefs()

	syncBatchCount := 0
	onlineOnlyCount := 0
	seen := make(map[string]bool, len(cat.Operations))
	for _, op := range cat.Operations {
		if seen[op.Action] {
			t.Fatalf("duplicate sync action %q", op.Action)
		}
		seen[op.Action] = true

		switch op.Mode {
		case SyncModeOfflineAndOnline:
			if syncdomain.IsOnlineOnlyAction(op.Action) {
				t.Fatalf("action %q marked offline_and_online in catalog but IsOnlineOnlyAction=true", op.Action)
			}
			if !op.SyncBatchSupported {
				t.Fatalf("offline_and_online action %q must have syncBatchSupported=true in Phase 2", op.Action)
			}
			syncBatchCount++
			if !syncdomain.IsSupportedSyncAction(op.Action) {
				t.Fatalf("action %q marked syncBatchSupported=true but IsSupportedSyncAction=false", op.Action)
			}
			const prefix = "schemas.json#/$defs/"
			if !strings.HasPrefix(op.PayloadSchemaRef, prefix) {
				t.Fatalf("action %q missing valid payloadSchemaRef: %q", op.Action, op.PayloadSchemaRef)
			}
			defName := strings.TrimPrefix(op.PayloadSchemaRef, prefix)
			if _, ok := defs[defName]; !ok {
				t.Fatalf("action %q references missing schema %q", op.Action, defName)
			}
		case SyncModeOnlineOnly:
			onlineOnlyCount++
			if !syncdomain.IsOnlineOnlyAction(op.Action) {
				t.Fatalf("action %q marked online_only in catalog but IsOnlineOnlyAction=false", op.Action)
			}
			if op.SyncBatchSupported {
				t.Fatalf("online-only action %q must not have syncBatchSupported=true", op.Action)
			}
		default:
			t.Fatalf("unsupported mode %q on action %q", op.Mode, op.Action)
		}
	}
	if syncBatchCount != 19 {
		t.Fatalf("syncBatchCount=%d, want 19", syncBatchCount)
	}
	if onlineOnlyCount != 5 {
		t.Fatalf("onlineOnlyCount=%d, want 5", onlineOnlyCount)
	}
}

func TestSchemasEnumsRefsAndOpenAPIIntegrity(t *testing.T) {
	schemasDoc := BuildSchemasDocument()
	defs := schemasDoc["$defs"].(map[string]any)

	// Verify all $ref in schemas.json resolve cleanly.
	assertAllRefsResolve(t, schemasDoc, "#/$defs/", defs)

	// Verify all $ref in openapi.json resolve cleanly against components.
	openAPIDoc := BuildOpenAPIDocument()
	if openAPIDoc["openapi"] != "3.1.0" {
		t.Fatalf("openapi=%v, want 3.1.0", openAPIDoc["openapi"])
	}
	components := openAPIDoc["components"].(map[string]any)
	oaSchemas := components["schemas"].(map[string]any)
	oaParams := components["parameters"].(map[string]any)
	oaResponses := components["responses"].(map[string]any)
	assertAllRefsResolve(t, openAPIDoc, "#/components/schemas/", oaSchemas)
	assertAllRefsResolve(t, openAPIDoc, "#/components/parameters/", oaParams)
	assertAllRefsResolve(t, openAPIDoc, "#/components/responses/", oaResponses)

	// Count operations in OpenAPI to ensure all 70 Phase 1 + Phase 2 + Phase 3 routes/methods are exported.
	paths := openAPIDoc["paths"].(map[string]any)
	opCount := 0
	for _, p := range paths {
		opCount += len(p.(map[string]any))
	}
	if opCount != 70 {
		t.Fatalf("OpenAPI operation count=%d, want 70", opCount)
	}

	// Verify money & UUIDv7 regexes match live Go domain rules.
	moneyPattern := defs["DecimalMoney"].(map[string]any)["pattern"].(string)
	moneyRe := regexp.MustCompile(moneyPattern)
	for _, valid := range []string{"0.00", "12.50", "9999999999.99"} {
		if !moneyRe.MatchString(valid) {
			t.Errorf("DecimalMoney pattern %q rejected valid %q", moneyPattern, valid)
		}
	}
	for _, invalid := range []string{"12.5", "01.00", "-1.00", "12,50", "12.500", "abc"} {
		if moneyRe.MatchString(invalid) {
			t.Errorf("DecimalMoney pattern %q accepted invalid %q", moneyPattern, invalid)
		}
	}

	uuidPattern := defs["UUIDv7"].(map[string]any)["pattern"].(string)
	uuidRe := regexp.MustCompile(uuidPattern)
	if v7 := uuid.Must(uuid.NewV7()).String(); !uuidRe.MatchString(v7) {
		t.Errorf("UUIDv7 pattern %q rejected real UUIDv7 %q", uuidPattern, v7)
	}
	if v4 := uuid.New().String(); uuidRe.MatchString(v4) {
		t.Errorf("UUIDv7 pattern %q accepted UUIDv4 %q", uuidPattern, v4)
	}

	// Check live Go domain enums match schemas.json enums.
	checkEnum := func(name string, validFn func(string) bool, wantLen int) {
		raw := defs[name].(map[string]any)["enum"].([]string)
		if len(raw) != wantLen {
			t.Fatalf("%s len=%d, want %d", name, len(raw), wantLen)
		}
		for _, v := range raw {
			if !validFn(v) {
				t.Errorf("%s contains value %q rejected by domain Valid()", name, v)
			}
		}
	}
	checkEnum("RecordStatus", func(s string) bool { return invdomain.RecordStatus(s).Valid() }, 2)
	checkEnum("ItemKind", func(s string) bool { return invdomain.ItemKind(s).Valid() }, 3)
	checkEnum("BaseUnit", func(s string) bool { return invdomain.BaseUnit(s).Valid() }, 8)
	checkEnum("AssetStatus", func(s string) bool { return invdomain.AssetStatus(s).Valid() }, 5)
	checkEnum("UOMUsageRole", func(s string) bool { return invdomain.UOMUsageRole(s).Valid() }, 3)
	checkEnum("LocationType", func(s string) bool { return invdomain.LocationType(s).Valid() }, 5)
	checkEnum("LocationRole", func(s string) bool { return invdomain.LocationRole(s).Valid() }, 5)
	checkEnum("ItemAlertStatus", func(s string) bool { return invdomain.ItemAlertStatus(s).Valid() }, 3)
	checkEnum("MovementKind", func(s string) bool { return invdomain.MovementKind(s).Valid() }, 11)
	checkEnum("RecordMovementKind", func(s string) bool {
		mk := invdomain.MovementKind(s)
		return mk.Valid() && mk != invdomain.MovementTransferIn
	}, 10)
	checkEnum("ItemLookupMatchBy", func(s string) bool { return invdomain.ItemLookupMatchBy(s).Valid() }, 3)
	checkEnum("RFIDTagType", func(s string) bool { return invdomain.RFIDTagType(s).Valid() }, 2)
	checkEnum("RFIDTargetType", func(s string) bool { return invdomain.RFIDTargetType(s).Valid() }, 5)
	checkEnum("RFIDTagStatus", func(s string) bool { return invdomain.RFIDTagStatus(s).Valid() }, 5)
	checkEnum("CaptureMethod", func(s string) bool { return invdomain.CaptureMethod(s).Valid() }, 6)
	checkEnum("BatchStatus", func(s string) bool { return invdomain.BatchStatus(s).Valid() }, 3)
	checkEnum("ExpiryBand", func(s string) bool { return invdomain.ExpiryBand(s).Valid() }, 5)
	checkEnum("ClientUploadMediaPurpose", func(s string) bool { return mediadomain.Purpose(s).ClientUploadValid() }, 4)
	checkEnum("MediaPurpose", func(s string) bool { return mediadomain.Purpose(s).Valid() }, 5)
	checkEnum("MediaStatus", func(s string) bool { return mediadomain.Status(s).Valid() }, 3)
	checkEnum("StarterTemplateProfile", func(s string) bool { return invdomain.TemplateProfile(s).Valid() }, 5)
	checkEnum("IncidentType", func(s string) bool { return invdomain.IncidentType(s).Valid() }, 6)
	checkEnum("IncidentStatus", func(s string) bool { return invdomain.IncidentStatus(s).Valid() }, 3)
	checkEnum("ABCScope", func(s string) bool { return invdomain.ABCScope(s).Valid() }, 4)
	checkEnum("CycleCountStatus", func(s string) bool { return invdomain.CycleCountStatus(s).Valid() }, 3)
	checkEnum("RestockOrderStatus", func(s string) bool { return invdomain.RestockOrderStatus(s).Valid() }, 5)
	checkEnum("ScanDirection", func(s string) bool { return rfiddomain.ScanDirection(s).Valid() }, 4)
	checkEnum("ABCClass", func(s string) bool { return analyticsdomain.ABCClass(s).Valid() }, 3)
	checkEnum("SyncConflictResolution", func(s string) bool { return syncdomain.ResolutionKind(s).Valid() }, 2)
	checkEnum("ExportReportKind", func(s string) bool { return exportsdomain.ReportKind(s).Valid() }, 6)
	checkEnum("ExportFormat", func(s string) bool { return exportsdomain.ExportFormat(s).Valid() }, 3)
	checkEnum("ExportJobStatus", func(s string) bool { return exportsdomain.JobStatus(s).Valid() }, 4)
	checkEnum("CSVDelimiter", func(s string) bool { return exportsdomain.CSVDelimiter(s).Valid() }, 2)
	checkEnum("LabelPreset", func(s string) bool { return exportsdomain.LabelPreset(s).Valid() }, 4)
	checkEnum("ImportEntityKind", func(s string) bool { return importsdomain.EntityKind(s).Valid() }, 6)
	checkEnum("ImportFileFormat", func(s string) bool { return importsdomain.FileFormat(s).Valid() }, 2)
	checkEnum("ImportMode", func(s string) bool { return importsdomain.ImportMode(s).Valid() }, 2)
	checkEnum("ImportCommitPolicy", func(s string) bool { return importsdomain.CommitPolicy(s).Valid() }, 2)
	checkEnum("ImportDateFormat", func(s string) bool { return importsdomain.DateFormat(s).Valid() }, 3)
	checkEnum("ImportDecimalFormat", func(s string) bool { return importsdomain.DecimalFormat(s).Valid() }, 2)
	checkEnum("ImportJobStatus", func(s string) bool { return importsdomain.JobStatus(s).Valid() }, 7)
	checkEnum("ImportRowStatus", func(s string) bool { return importsdomain.RowStatus(s).Valid() }, 5)

	// Verify PATCH non-nullable fields do not declare null and minProperties is enforced.
	assertNonNullableProps := func(schemaName string, wantMinProps int, nonNullable []string, nullableFields []string) {
		schema := defs[schemaName].(map[string]any)
		if minP, _ := schema["minProperties"].(int); minP != wantMinProps {
			t.Fatalf("%s minProperties=%v, want %d", schemaName, schema["minProperties"], wantMinProps)
		}
		props := schema["properties"].(map[string]any)
		for _, f := range nonNullable {
			propMap := props[f].(map[string]any)
			if _, hasAnyOf := propMap["anyOf"]; hasAnyOf {
				t.Errorf("%s.%s must not allow null (found anyOf)", schemaName, f)
			}
		}
		for _, f := range nullableFields {
			propMap := props[f].(map[string]any)
			anyOf, ok := propMap["anyOf"].([]any)
			if !ok || len(anyOf) != 2 {
				t.Errorf("%s.%s expected nullable anyOf schema", schemaName, f)
			}
		}
	}
	assertNonNullableProps(
		"UpdateLocationRequest",
		2,
		[]string{"expectedVersion", "name", "code", "locationType", "locationRole", "qrToken", "status"},
		[]string{"parentId", "rfidEpc", "mapX", "mapY"},
	)
	assertNonNullableProps(
		"UpdateSupplierRequest",
		2,
		[]string{"expectedVersion", "name", "status"},
		[]string{"phoneCode", "phone", "email", "avgLeadTimeDays", "notes"},
	)
	assertNonNullableProps(
		"UpdateItemRequest",
		2,
		[]string{"expectedVersion", "qrToken", "name", "itemKind", "category", "customAttributes", "baseUnit", "minStock", "parLevel", "safetyStockDays", "status", "uoms"},
		[]string{"sku", "barcode", "photoMediaId", "templateItemCode", "packSizeNote", "orderingCost", "holdingCostAnnual", "preferredSupplierId", "defaultLocationId", "assetStatus", "maintenanceNotes", "nextMaintenanceDate", "lastUnitCost", "lastSalePrice", "currency", "notes"},
	)

	// Verify 500 InternalServerError and POST /v1/movements 200 Idempotent-Replayed header in OpenAPI.
	if _, ok := oaResponses["InternalServerError"]; !ok {
		t.Fatal("OpenAPI components.responses missing InternalServerError")
	}
	movPost := paths["/v1/movements"].(map[string]any)["post"].(map[string]any)
	mov200 := movPost["responses"].(map[string]any)["200"].(map[string]any)
	movHeaders, ok := mov200["headers"].(map[string]any)
	if !ok {
		t.Fatal("POST /v1/movements 200 response missing headers")
	}
	if _, ok := movHeaders["Idempotent-Replayed"]; !ok {
		t.Fatal("POST /v1/movements 200 response missing Idempotent-Replayed header")
	}
}

func TestOpenAPIRoutesMatchLiveServeMux(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(http.ResponseWriter, *http.Request) {})
	authhttp.NewHandler(nil, nil, nil).RegisterRoutes(mux)
	wshttp.NewHandler(nil, nil, nil, nil).RegisterRoutes(mux)
	mediahttp.NewHandler(nil, nil, nil, nil).RegisterRoutes(mux)
	invhttp.NewLocationHandler(nil, nil, nil, nil).RegisterRoutes(mux)
	invhttp.NewSupplierHandler(nil, nil, nil, nil).RegisterRoutes(mux)
	invhttp.NewItemHandler(nil, nil, nil, nil).RegisterRoutes(mux)
	invhttp.NewMovementHandler(nil, nil, nil, nil).RegisterRoutes(mux)
	invhttp.NewAlertTemplateHandler(nil, nil, nil, nil).RegisterRoutes(mux)
	invhttp.NewIncidentHandler(nil, nil, nil, nil).RegisterRoutes(mux)
	invhttp.NewCycleCountHandler(nil, nil, nil, nil).RegisterRoutes(mux)
	invhttp.NewRestockHandler(nil, nil, nil, nil).RegisterRoutes(mux)
	rfidhttp.NewHandler(nil, nil, nil, nil, nil).RegisterRoutes(mux)
	analyticshttp.NewHandler(nil, nil, nil, nil).RegisterRoutes(mux)
	exportshttp.NewHandler(nil, nil, nil, nil).RegisterRoutes(mux)
	importshttp.NewHandler(nil, nil, nil, nil).RegisterRoutes(mux)
	synchttp.NewHandler(nil, nil, nil, nil, nil).RegisterRoutes(mux)

	openAPIDoc := BuildOpenAPIDocument()
	paths := openAPIDoc["paths"].(map[string]any)
	sampleUUID := uuid.Must(uuid.NewV7()).String()
	paramRe := regexp.MustCompile(`\{[^}]+\}`)

	for pathTemplate, rawItem := range paths {
		pathItem := rawItem.(map[string]any)
		concretePath := paramRe.ReplaceAllString(pathTemplate, sampleUUID)
		for method, rawOp := range pathItem {
			upperMethod := strings.ToUpper(method)
			req := httptest.NewRequest(upperMethod, concretePath, nil)
			_, matchedPattern := mux.Handler(req)
			wantPattern := upperMethod + " " + pathTemplate
			if matchedPattern != wantPattern {
				t.Errorf("OpenAPI route %s %s matched live pattern %q, want %q", upperMethod, pathTemplate, matchedPattern, wantPattern)
			}

			op := rawOp.(map[string]any)
			responses := op["responses"].(map[string]any)
			if pathTemplate != "/healthz" {
				if _, ok := responses["500"]; !ok {
					t.Errorf("OpenAPI operation %s %s missing 500 InternalServerError response", upperMethod, pathTemplate)
				}
			}
		}
	}
}

func TestExportAndCheckRoundTrip(t *testing.T) {
	dir := t.TempDir()
	if err := Export(dir); err != nil {
		t.Fatalf("Export: %v", err)
	}
	if err := Check(dir); err != nil {
		t.Fatalf("Check after fresh Export failed: %v", err)
	}

	// Drift detection on modified content.
	target := filepath.Join(dir, ArtifactErrorCodes)
	if err := os.WriteFile(target, []byte(`{"drift":true}`+"\n"), 0o644); err != nil {
		t.Fatalf("WriteFile drift: %v", err)
	}
	if err := Check(dir); err == nil {
		t.Fatal("Check succeeded despite drifted error-codes.json")
	}

	// Restore, then test extra file detection.
	if err := Export(dir); err != nil {
		t.Fatalf("re-Export: %v", err)
	}
	extra := filepath.Join(dir, "extra.json")
	if err := os.WriteFile(extra, []byte("{}\n"), 0o644); err != nil {
		t.Fatalf("WriteFile extra: %v", err)
	}
	if err := Check(dir); err == nil {
		t.Fatal("Check succeeded despite unexpected extra.json")
	}
	_ = os.Remove(extra)

	// Missing file detection.
	if err := os.Remove(target); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if err := Check(dir); err == nil {
		t.Fatal("Check succeeded despite missing error-codes.json")
	}

	// Non-directory path should surface ReadDir error cleanly instead of being silently ignored.
	regularFile := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(regularFile, []byte("x"), 0o644); err != nil {
		t.Fatalf("WriteFile regularFile: %v", err)
	}
	if err := Check(regularFile); err == nil || !strings.Contains(err.Error(), "read contracts directory") {
		t.Fatalf("Check(regularFile) err = %v, want read contracts directory error", err)
	}
}

func assertAllRefsResolve(t *testing.T, root any, prefix string, targetMap map[string]any) {
	t.Helper()
	switch val := root.(type) {
	case map[string]any:
		for k, elem := range val {
			if k == "$ref" {
				s, ok := elem.(string)
				if !ok {
					t.Fatalf("non-string $ref: %#v", elem)
				}
				if strings.HasPrefix(s, prefix) {
					key := strings.TrimPrefix(s, prefix)
					if _, exists := targetMap[key]; !exists {
						t.Fatalf("unresolved $ref %q", s)
					}
				}
				continue
			}
			assertAllRefsResolve(t, elem, prefix, targetMap)
		}
	case []any:
		for _, elem := range val {
			assertAllRefsResolve(t, elem, prefix, targetMap)
		}
	}
}
