package domain_test

import (
	"errors"
	"math"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/odiseo0/magatzem-api/internal/inventory/domain"
)

func TestEnumsValidity(t *testing.T) {
	if !domain.StatusActive.Valid() || !domain.StatusInactive.Valid() || domain.RecordStatus("archived").Valid() {
		t.Fatal("unexpected RecordStatus.Valid result")
	}
	if !domain.ItemKindConsumable.Valid() || !domain.ItemKindExpirableConsumable.Valid() || !domain.ItemKindReusableAsset.Valid() || domain.ItemKind("other").Valid() {
		t.Fatal("unexpected ItemKind.Valid result")
	}
	for _, u := range []domain.BaseUnit{domain.BaseUnitUnit, domain.BaseUnitBox, domain.BaseUnitPack, domain.BaseUnitBottle, domain.BaseUnitRoll, domain.BaseUnitSet, domain.BaseUnitKit, domain.BaseUnitTray} {
		if !u.Valid() {
			t.Fatalf("expected BaseUnit %q valid", u)
		}
	}
	if domain.BaseUnit("kg").Valid() {
		t.Fatal("unexpected BaseUnit(kg) valid")
	}
	for _, lt := range []domain.LocationType{domain.LocationTypeWarehouse, domain.LocationTypeZone, domain.LocationTypeAisle, domain.LocationTypeRack, domain.LocationTypeBin} {
		if !lt.Valid() {
			t.Fatalf("expected LocationType %q valid", lt)
		}
	}
	if domain.LocationType("shelf").Valid() {
		t.Fatal("unexpected LocationType(shelf) valid")
	}
	for _, lr := range []domain.LocationRole{domain.LocationRolePickFace, domain.LocationRoleReserve, domain.LocationRoleDock, domain.LocationRoleQuarantine, domain.LocationRoleTransit} {
		if !lr.Valid() {
			t.Fatalf("expected LocationRole %q valid", lr)
		}
	}
	if domain.LocationRole("staging").Valid() {
		t.Fatal("unexpected LocationRole(staging) valid")
	}
	for _, cm := range []domain.CaptureMethod{domain.CaptureMethodManual, domain.CaptureMethodBarcode, domain.CaptureMethodQR, domain.CaptureMethodRFIDUHF, domain.CaptureMethodRFIDNFC, domain.CaptureMethodExternalAPI} {
		if !cm.Valid() {
			t.Fatalf("expected CaptureMethod %q valid", cm)
		}
	}
	if domain.CaptureMethod("voice").Valid() {
		t.Fatal("unexpected CaptureMethod(voice) valid")
	}
	for _, bs := range []domain.BatchStatus{domain.BatchStatusActive, domain.BatchStatusQuarantined, domain.BatchStatusDepleted} {
		if !bs.Valid() {
			t.Fatalf("expected BatchStatus %q valid", bs)
		}
	}
	if domain.BatchStatus("expired").Valid() {
		t.Fatal("unexpected BatchStatus(expired) valid")
	}
	for _, eb := range []domain.ExpiryBand{domain.ExpiryBandExpired, domain.ExpiryBandExpiring30d, domain.ExpiryBandExpiring60d, domain.ExpiryBandExpiring90d, domain.ExpiryBandValid} {
		if !eb.Valid() {
			t.Fatalf("expected ExpiryBand %q valid", eb)
		}
	}
	if domain.ExpiryBand("soon").Valid() {
		t.Fatal("unexpected ExpiryBand(soon) valid")
	}
}

func TestMoneyAndCoordinates(t *testing.T) {
	validAmounts := []struct {
		in    string
		minor int64
	}{
		{"0.00", 0},
		{"12.50", 1250},
		{" 99.99 ", 9999},
		{"9999999999.99", 999_999_999_999},
	}
	for _, tc := range validAmounts {
		got, minor, err := domain.ParseDecimalAmount(tc.in)
		if err != nil {
			t.Fatalf("ParseDecimalAmount(%q): %v", tc.in, err)
		}
		if minor != tc.minor {
			t.Fatalf("ParseDecimalAmount(%q) minor = %d, want %d", tc.in, minor, tc.minor)
		}
		formatted, err := domain.FormatMinorUnits(minor)
		if err != nil || formatted != got {
			t.Fatalf("FormatMinorUnits(%d) = (%q, %v), want %q", minor, formatted, err, got)
		}
	}

	invalidAmounts := []string{"", "-1.00", "+1.00", "12", "12.5", "12.500", "01.50", "10000000000.00", "abc.00", "12.ab", "12.5\x00"}
	for _, raw := range invalidAmounts {
		if _, _, err := domain.ParseDecimalAmount(raw); !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("ParseDecimalAmount(%q): expected ErrValidation, got %v", raw, err)
		}
	}

	m, err := domain.ParseMoney("12.50", "USD")
	if err != nil || !m.IsPositive() || m.IsZero() {
		t.Fatalf("ParseMoney: %+v, err=%v", m, err)
	}
	if err := m.Validate(); err != nil {
		t.Fatalf("Money.Validate: %v", err)
	}
	if badMoney := (domain.Money{Amount: "0.00", Currency: "usd"}); badMoney.Validate() == nil || badMoney.IsZero() {
		t.Fatalf("expected invalid currency Money to fail Validate and IsZero=false: %+v", badMoney)
	}
	if _, err := (domain.Money{Amount: "10.00", Currency: "usd"}).MinorUnits(); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("expected MinorUnits to reject lowercase currency, got %v", err)
	}
	if _, err := domain.ParseMoney("12.50", "usd"); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("expected lowercase currency rejected, got %v", err)
	}

	amt := " 10.00 "
	curr := "USD"
	if err := domain.ValidateMoneyCurrencyPair([]*string{&amt}, nil); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("amount without currency should fail, got %v", err)
	}
	if err := domain.ValidateMoneyCurrencyPair([]*string{nil}, &curr); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("currency without amount should fail, got %v", err)
	}
	if err := domain.ValidateMoneyCurrencyPair([]*string{&amt, nil}, &curr); err != nil {
		t.Fatalf("coherent pair failed: %v", err)
	}
	if amt != " 10.00 " || curr != "USD" {
		t.Fatalf("ValidateMoneyCurrencyPair mutated caller strings: amt=%q curr=%q", amt, curr)
	}

	coordCases := []struct {
		in   string
		want string
	}{
		{"0", "0.00"},
		{"-0.00", "0.00"},
		{"-3.5", "-3.50"},
		{"123456.78", "123456.78"},
	}
	for _, tc := range coordCases {
		got, err := domain.ParseCoordinate(tc.in)
		if err != nil || got != tc.want {
			t.Fatalf("ParseCoordinate(%q) = (%q, %v), want %q", tc.in, got, err, tc.want)
		}
	}
	for _, bad := range []string{"", "1234567.00", "01.00", "1.234", "1."} {
		if _, err := domain.ParseCoordinate(bad); !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("ParseCoordinate(%q): expected ErrValidation, got %v", bad, err)
		}
	}
}

func TestAdaptiveItemAndMovementRules(t *testing.T) {
	cost := "10.00"
	hcZero := "0.00"
	curr := "USD"
	assetOp := domain.AssetStatusOperational
	maintNotes := "Calibrated monthly"
	maintDate := time.Date(2027, 1, 15, 0, 0, 0, 0, time.UTC)

	if err := domain.ValidateItemInput(domain.ItemValidationInput{
		Name: "Mask", Category: "PPE", ItemKind: domain.ItemKindConsumable, BaseUnit: domain.BaseUnitBox,
		Status: domain.StatusActive, MinStock: 5, ParLevel: 4,
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("parLevel < minStock should fail, got %v", err)
	}

	if err := domain.ValidateItemInput(domain.ItemValidationInput{
		Name: "Gloves", Category: "PPE", ItemKind: domain.ItemKindConsumable, BaseUnit: domain.BaseUnitBox,
		Status: domain.StatusActive, MinStock: 5, ParLevel: 10, HoldingCostAnnual: &hcZero, Currency: &curr,
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("holdingCostAnnual = 0 should fail, got %v", err)
	}

	if err := domain.ValidateItemInput(domain.ItemValidationInput{
		Name: "Gloves", Category: "PPE", ItemKind: domain.ItemKindConsumable, BaseUnit: domain.BaseUnitBox,
		Status: domain.StatusActive, AssetStatus: &assetOp,
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("assetStatus on consumable should fail, got %v", err)
	}

	if err := domain.ValidateItemInput(domain.ItemValidationInput{
		Name: "Torque Wrench", Category: "Tools", ItemKind: domain.ItemKindReusableAsset, BaseUnit: domain.BaseUnitUnit,
		Status: domain.StatusActive, LastUnitCost: &cost, Currency: &curr,
		AssetStatus: &assetOp, MaintenanceNotes: &maintNotes, NextMaintenanceDate: &maintDate,
	}); err != nil {
		t.Fatalf("valid reusable_asset failed: %v", err)
	}

	loc1 := uuid.MustParse("019b2a10-0000-7000-8000-000000000001")
	loc2 := uuid.MustParse("019b2a10-0000-7000-8000-000000000002")

	// Positive cycle count adjustment on expirable_consumable without batch -> ErrBatchRequiredPositiveAdjustment.
	err := domain.ValidateMovementRule(domain.MovementRuleInput{
		ItemKind:      domain.ItemKindExpirableConsumable,
		MovementKind:  domain.MovementCycleCountAdjustment,
		CaptureMethod: domain.CaptureMethodManual,
		LocationID:    loc1,
		QtyDelta:      3,
	})
	if !errors.Is(err, domain.ErrBatchRequiredPositiveAdjustment) {
		t.Fatalf("positive cycle count without batch: got %v, want ErrBatchRequiredPositiveAdjustment", err)
	}

	// Transfer to distinct location passes.
	if err := domain.ValidateMovementRule(domain.MovementRuleInput{
		ItemKind:         domain.ItemKindConsumable,
		MovementKind:     domain.MovementTransferOut,
		CaptureMethod:    domain.CaptureMethodQR,
		LocationID:       loc1,
		TargetLocationID: &loc2,
		QtyDelta:         -2,
	}); err != nil {
		t.Fatalf("valid transfer_out failed: %v", err)
	}

	// Transfer to same location fails.
	if err := domain.ValidateMovementRule(domain.MovementRuleInput{
		ItemKind:         domain.ItemKindConsumable,
		MovementKind:     domain.MovementTransferOut,
		CaptureMethod:    domain.CaptureMethodQR,
		LocationID:       loc1,
		TargetLocationID: &loc1,
		QtyDelta:         -2,
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("self-transfer should fail, got %v", err)
	}

	// Ambiguous batchId + batchCode, batchCode on outflow, zero expiresAt, and transfer_in without batch on expirable_consumable all fail.
	bCode := "L-01"
	expDate := time.Date(2027, 6, 1, 0, 0, 0, 0, time.UTC)
	zeroDate := time.Time{}
	if err := domain.ValidateMovementRule(domain.MovementRuleInput{
		ItemKind:      domain.ItemKindExpirableConsumable,
		MovementKind:  domain.MovementPurchaseIn,
		CaptureMethod: domain.CaptureMethodManual,
		LocationID:    loc1,
		QtyDelta:      5,
		BatchID:       &loc2,
		BatchCode:     &bCode,
		ExpiresAt:     &expDate,
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("combining batchId and batchCode should fail, got %v", err)
	}
	if err := domain.ValidateMovementRule(domain.MovementRuleInput{
		ItemKind:      domain.ItemKindExpirableConsumable,
		MovementKind:  domain.MovementUsageOut,
		CaptureMethod: domain.CaptureMethodManual,
		LocationID:    loc1,
		QtyDelta:      -1,
		BatchCode:     &bCode,
		ExpiresAt:     &expDate,
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("batchCode/expiresAt on outflow should fail, got %v", err)
	}
	if err := domain.ValidateMovementRule(domain.MovementRuleInput{
		ItemKind:      domain.ItemKindExpirableConsumable,
		MovementKind:  domain.MovementPurchaseIn,
		CaptureMethod: domain.CaptureMethodManual,
		LocationID:    loc1,
		QtyDelta:      5,
		BatchCode:     &bCode,
		ExpiresAt:     &zeroDate,
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("zero expiresAt should fail, got %v", err)
	}
	if err := domain.ValidateMovementRule(domain.MovementRuleInput{
		ItemKind:         domain.ItemKindExpirableConsumable,
		MovementKind:     domain.MovementTransferIn,
		CaptureMethod:    domain.CaptureMethodManual,
		LocationID:       loc1,
		TargetLocationID: &loc2,
		QtyDelta:         2,
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("transfer_in without batch on expirable_consumable should fail, got %v", err)
	}
}

func TestValidateLocationAndSupplier(t *testing.T) {
	wsID := uuid.MustParse("019b2a10-0000-7000-8000-000000000001")
	locID := uuid.MustParse("019b2a10-0000-7000-8000-000000000002")
	epc := " e280loc01 "
	mapX := "-12.5"
	loc := domain.Location{
		ID:           locID,
		WorkspaceID:  wsID,
		Name:         "  Pasillo A  ",
		Code:         " A-01 ",
		LocationType: domain.LocationTypeAisle,
		LocationRole: domain.LocationRolePickFace,
		QRToken:      " loc_abc ",
		RFIDEPC:      &epc,
		MapX:         &mapX,
		Status:       domain.StatusActive,
	}
	if err := domain.ValidateLocation(&loc); err != nil {
		t.Fatalf("ValidateLocation valid: %v", err)
	}
	if loc.Name != "Pasillo A" || loc.Code != "A-01" || *loc.RFIDEPC != "E280LOC01" || *loc.MapX != "-12.50" {
		t.Fatalf("unexpected normalized location: %+v", loc)
	}
	loc.ParentID = &locID
	if err := domain.ValidateLocation(&loc); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("self parentId should fail, got %v", err)
	}

	blankPhone := "   "
	sup := domain.Supplier{
		ID:          locID,
		WorkspaceID: wsID,
		Name:        " Acme ",
		Phone:       &blankPhone,
		Status:      domain.StatusActive,
	}
	if err := domain.ValidateSupplier(&sup); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("blank phone should fail, got %v", err)
	}
	for _, badEmail := range []string{"@", "a@", "@b", "Name <a@b.com>", "bad email@test.com"} {
		em := badEmail
		badSup := domain.Supplier{ID: locID, WorkspaceID: wsID, Name: "Acme", Email: &em, Status: domain.StatusActive}
		if err := domain.ValidateSupplier(&badSup); !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("bad email %q should fail, got %v", badEmail, err)
		}
	}
	goodEmail := "ventas@acme.test"
	goodSup := domain.Supplier{ID: locID, WorkspaceID: wsID, Name: "Acme", Email: &goodEmail, Status: domain.StatusActive}
	if err := domain.ValidateSupplier(&goodSup); err != nil {
		t.Fatalf("valid email should pass, got %v", err)
	}
}

func TestValidateItemAndUOMAndAlertStatus(t *testing.T) {
	if got := domain.ComputeAlertStatus(0, 5); got != domain.ItemAlertOutOfStock {
		t.Fatalf("ComputeAlertStatus(0,5) = %q, want out_of_stock", got)
	}
	if got := domain.ComputeAlertStatus(5, 5); got != domain.ItemAlertLowStock {
		t.Fatalf("ComputeAlertStatus(5,5) = %q, want low_stock", got)
	}
	if got := domain.ComputeAlertStatus(6, 5); got != domain.ItemAlertOK {
		t.Fatalf("ComputeAlertStatus(6,5) = %q, want ok", got)
	}

	qr, err := domain.GenerateItemQRToken()
	if err != nil || len(qr) <= 4 {
		t.Fatalf("GenerateItemQRToken: (%q, %v)", qr, err)
	}

	wsID := uuid.MustParse("019b2a10-0000-7000-8000-000000000001")
	itemID := uuid.MustParse("019b2a10-0000-7000-8000-000000000002")
	uomID := uuid.MustParse("019b2a10-0000-7000-8000-000000000003")
	cost := " 12.50 "
	curr := " usd "
	assetOp := domain.AssetStatusOperational
	maintDate := " 2027-06-30 "

	item := domain.Item{
		ID:                  itemID,
		WorkspaceID:         wsID,
		QRToken:             " " + qr + " ",
		Name:                " Taladro Percutor ",
		ItemKind:            domain.ItemKindReusableAsset,
		Category:            " Herramientas ",
		BaseUnit:            domain.BaseUnitUnit,
		MinStock:            1,
		ParLevel:            2,
		LastUnitCost:        &cost,
		Currency:            &curr,
		AssetStatus:         &assetOp,
		NextMaintenanceDate: &maintDate,
		Status:              domain.StatusActive,
	}
	// Lowercase currency must be rejected even after trimming.
	if err := domain.ValidateItem(&item); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("expected lowercase currency rejected, got %v", err)
	}
	usd := " USD "
	item.Currency = &usd
	if err := domain.ValidateItem(&item); err != nil {
		t.Fatalf("ValidateItem valid reusable asset: %v", err)
	}
	if *item.LastUnitCost != "12.50" || *item.Currency != "USD" || *item.NextMaintenanceDate != "2027-06-30" {
		t.Fatalf("expected normalized item fields, got cost=%v curr=%v date=%v", *item.LastUnitCost, *item.Currency, *item.NextMaintenanceDate)
	}

	bc := " 7501234567890 "
	uom := domain.ItemUOM{
		ID:           uomID,
		WorkspaceID:  wsID,
		ItemID:       itemID,
		UOMCode:      " BOX12 ",
		UOMLabel:     " Caja x 12 ",
		FactorToBase: 12,
		Barcode:      &bc,
		UsageRole:    domain.UOMUsageRolePurchase,
	}
	if err := domain.ValidateItemUOMRecord(&uom); err != nil {
		t.Fatalf("ValidateItemUOMRecord valid: %v", err)
	}
	if uom.UOMCode != "BOX12" || uom.UOMLabel != "Caja x 12" || *uom.Barcode != "7501234567890" {
		t.Fatalf("unexpected normalized uom: %+v", uom)
	}

	uom.FactorToBase = 0
	if err := domain.ValidateItemUOMRecord(&uom); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("expected factorToBase <= 0 rejected, got %v", err)
	}

	// Zero civil date "0001-01-01" rejected.
	if _, err := domain.ParseCivilDate("0001-01-01"); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("expected 0001-01-01 date rejected, got %v", err)
	}

	// NUL byte inside customAttributes rejected.
	nulItem := item
	nulItem.CustomAttributes = map[string]any{"nested": []any{"bad\x00val"}}
	if err := domain.ValidateItem(&nulItem); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("expected NUL byte in customAttributes rejected, got %v", err)
	}

	// int32 bounds on quantities and qtyDelta (including math.MinInt negation safety).
	if err := domain.ValidateItemInput(domain.ItemValidationInput{
		Name: "Mask", Category: "PPE", ItemKind: domain.ItemKindConsumable, BaseUnit: domain.BaseUnitBox,
		Status: domain.StatusActive, MinStock: math.MaxInt32 + 1, ParLevel: math.MaxInt32 + 1,
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("expected minStock > MaxInt32 rejected, got %v", err)
	}
	if err := domain.MovementPurchaseIn.ValidateDelta(math.MaxInt32 + 1); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("expected qtyDelta > MaxInt32 rejected, got %v", err)
	}
	if err := domain.MovementUsageOut.ValidateDelta(math.MinInt); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("expected qtyDelta = math.MinInt rejected, got %v", err)
	}
}
