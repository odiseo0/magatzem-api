package application_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/odiseo0/magatzem-api/internal/analytics/application"
	"github.com/odiseo0/magatzem-api/internal/analytics/domain"
	analyticshttp "github.com/odiseo0/magatzem-api/internal/analytics/http"
	"github.com/odiseo0/magatzem-api/internal/analytics/repository"
	auditrepo "github.com/odiseo0/magatzem-api/internal/audit/repository"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	invapp "github.com/odiseo0/magatzem-api/internal/inventory/application"
	invdomain "github.com/odiseo0/magatzem-api/internal/inventory/domain"
	invrepo "github.com/odiseo0/magatzem-api/internal/inventory/repository"
	"github.com/odiseo0/magatzem-api/internal/platform/dbtest"
	"github.com/odiseo0/magatzem-api/internal/platform/httputil"
	wsapp "github.com/odiseo0/magatzem-api/internal/workspaces/application"
	wsrepo "github.com/odiseo0/magatzem-api/internal/workspaces/repository"
)

func mustV7(t *testing.T) uuid.UUID {
	t.Helper()
	return uuid.Must(uuid.NewV7())
}

type stubAuthResolver struct {
	tokens map[string]authdomain.Principal
}

func (s stubAuthResolver) AuthenticateBearer(_ context.Context, rawToken string) (authdomain.Principal, error) {
	p, ok := s.tokens[rawToken]
	if !ok {
		return authdomain.Principal{}, authdomain.ErrInvalidToken
	}
	return p, nil
}

func TestAnalyticsEndpointsRBACAndPostgresKardex(t *testing.T) {
	pool, ctx := dbtest.OpenEphemeralDB(t, 6)
	auditRepo := auditrepo.NewPostgresRepository()
	wsSvc := wsapp.NewService(pool, wsrepo.NewPostgresRepository(), auditRepo)
	invRepo := invrepo.NewPostgresRepository()
	locSvc := invapp.NewLocationService(pool, invRepo, auditRepo, wsSvc)
	supSvc := invapp.NewSupplierService(pool, invRepo, auditRepo, wsSvc)
	itemSvc := invapp.NewItemService(pool, invRepo, auditRepo, wsSvc)
	movSvc := invapp.NewMovementService(pool, invRepo, auditRepo, wsSvc)
	analyticsSvc := application.NewService(pool, repository.NewPostgresRepository(), wsSvc)

	fixedNow := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	movSvc.WithClock(func() time.Time { return fixedNow })
	analyticsSvc.WithClock(func() time.Time { return fixedNow })

	wsID := mustV7(t)
	otherWS := mustV7(t)
	analystID := mustV7(t)
	noAnalyticID := mustV7(t)
	tokID := mustV7(t)

	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.users (id, auth_issuer, external_subject, email, password_hash, full_name, status)
		VALUES
			($1, 'https://auth.test/', 'sub-ana-yes', 'ana-yes@magatzem.test', NULL, 'Analyst', 'active'),
			($2, 'https://auth.test/', 'sub-ana-no', 'ana-no@magatzem.test', NULL, 'Operator', 'active')
	`, analystID, noAnalyticID); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspaces (id, name, time_zone, default_currency)
		VALUES ($1, 'Ana WS', 'UTC', 'USD'), ($2, 'Other WS', 'UTC', 'USD')
	`, wsID, otherWS); err != nil {
		t.Fatalf("seed workspaces: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspace_members (id, workspace_id, user_id, role, inventory_read, inventory_use, inventory_manage, analytics_read)
		VALUES
			($1, $3, $4, 'owner', 'granted', 'granted', 'granted', 'granted'),
			($2, $3, $5, 'member', 'granted', 'granted', 'granted', 'none')
	`, mustV7(t), mustV7(t), wsID, analystID, noAnalyticID); err != nil {
		t.Fatalf("seed members: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.integration_tokens (id, workspace_id, name, token_prefix, token_hash, scopes, status, created_by_user_id)
		VALUES ($1, $2, 'Token', 'mgz_it_ana01', $3, ARRAY['inventory:read']::text[], 'active', $4)
	`, tokID, wsID, strings.Repeat("e", 64), analystID); err != nil {
		t.Fatalf("seed token: %v", err)
	}

	analyst := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: analystID}
	noAnalytics := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: noAnalyticID}
	itPrincipal := authdomain.Principal{
		Kind: authdomain.PrincipalIntegrationToken, IntegrationTokenID: tokID, WorkspaceID: wsID, Scopes: []string{"inventory:read"},
	}

	loc, err := locSvc.Create(ctx, analyst, wsID, invapp.CreateLocationInput{
		Name: "Main", Code: "M-1", LocationType: invdomain.LocationTypeWarehouse,
	})
	if err != nil {
		t.Fatalf("CreateLocation: %v", err)
	}
	lead := 7
	sup, err := supSvc.Create(ctx, analyst, wsID, invapp.CreateSupplierInput{
		Name: "Sup 1", AvgLeadTimeDays: &lead,
	})
	if err != nil {
		t.Fatalf("CreateSupplier: %v", err)
	}

	costA := "10.00"
	saleA := "15.00"
	ordA := "25.00"
	holdA := "5.00"
	curr := "USD"
	itemA, err := itemSvc.Create(ctx, analyst, wsID, invapp.CreateItemInput{
		Name: "Top SKU", ItemKind: invdomain.ItemKindConsumable, Category: "Core", BaseUnit: invdomain.BaseUnitUnit,
		MinStock: 5, ParLevel: 20, SafetyStockDays: 3, OrderingCost: &ordA, HoldingCostAnnual: &holdA,
		LastUnitCost: &costA, LastSalePrice: &saleA, Currency: &curr, PreferredSupplierID: &sup.ID,
	})
	if err != nil {
		t.Fatalf("CreateItem A: %v", err)
	}
	costDead := "20.00"
	itemDead, err := itemSvc.Create(ctx, analyst, wsID, invapp.CreateItemInput{
		Name: "Dead SKU", ItemKind: invdomain.ItemKindConsumable, Category: "Legacy", BaseUnit: invdomain.BaseUnitUnit,
		LastUnitCost: &costDead, Currency: &curr,
	})
	if err != nil {
		t.Fatalf("CreateItem Dead: %v", err)
	}

	// Stock itemA: +50 in, then -45 sale_out (leaving 5 <= minStock 5 -> stockout/lowStock!).
	if _, err := movSvc.Record(ctx, analyst, wsID, invapp.RecordMovementInput{
		ItemID: itemA.ID, LocationID: loc.ID, MovementKind: invdomain.MovementPurchaseIn, QtyDelta: 50,
	}); err != nil {
		t.Fatalf("purchase_in itemA: %v", err)
	}
	if _, err := movSvc.Record(ctx, analyst, wsID, invapp.RecordMovementInput{
		ItemID: itemA.ID, LocationID: loc.ID, MovementKind: invdomain.MovementSaleOut, QtyDelta: -45,
		UnitCost: &costA, UnitSalePrice: &saleA, Currency: &curr,
	}); err != nil {
		t.Fatalf("sale_out itemA: %v", err)
	}

	// Dead stock: 3 units on hand with purchase_in 120 days ago.
	oldTime := fixedNow.AddDate(0, 0, -120)
	movSvc.WithClock(func() time.Time { return oldTime })
	if _, err := movSvc.Record(ctx, analyst, wsID, invapp.RecordMovementInput{
		ItemID: itemDead.ID, LocationID: loc.ID, MovementKind: invdomain.MovementPurchaseIn, QtyDelta: 3, OccurredAt: &oldTime,
	}); err != nil {
		t.Fatalf("old purchase_in itemDead: %v", err)
	}
	movSvc.WithClock(func() time.Time { return fixedNow })

	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	authMw := httputil.Auth(stubAuthResolver{
		tokens: map[string]authdomain.Principal{"tok-ana": analyst, "tok-no": noAnalytics, "tok-it": itPrincipal},
	}, logger)
	mux := http.NewServeMux()
	analyticshttp.NewHandler(analyticsSvc, authMw, wsSvc, logger).RegisterRoutes(mux)

	doGet := func(path, tok string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("X-Workspace-Id", wsID.String())
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// 1. Member without analytics_read, integration_token, and outsider workspace get 403 FORBIDDEN_PERMISSION.
	if rec := doGet("/v1/analytics/weekly-kpis", "tok-no"); rec.Code != http.StatusForbidden {
		t.Fatalf("no analytics_read status=%d, want 403", rec.Code)
	}
	if rec := doGet("/v1/analytics/weekly-kpis", "tok-it"); rec.Code != http.StatusForbidden {
		t.Fatalf("integration_token analytics status=%d, want 403", rec.Code)
	}
	otherReq := httptest.NewRequest(http.MethodGet, "/v1/analytics/weekly-kpis", nil)
	otherReq.Header.Set("Authorization", "Bearer tok-ana")
	otherReq.Header.Set("X-Workspace-Id", otherWS.String())
	otherRec := httptest.NewRecorder()
	mux.ServeHTTP(otherRec, otherReq)
	if otherRec.Code != http.StatusForbidden {
		t.Fatalf("other workspace analytics status=%d, want 403", otherRec.Code)
	}

	// 2. Invalid/malformed/unknown query params return 400 VALIDATION_ERROR.
	for _, badPath := range []string{
		"/v1/analytics/abc?windowDays=45",
		"/v1/analytics/abc?windowDays=",
		"/v1/analytics/abc?windowDays=90&windowDays=180",
		"/v1/analytics/abc?unknown=1",
		"/v1/analytics/weekly-kpis?extra=1",
	} {
		if rec := doGet(badPath, "tok-ana"); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s status=%d, want 400", badPath, rec.Code)
		}
	}

	// 3. Weekly KPIs match seeded Kardex data.
	recKPIs := doGet("/v1/analytics/weekly-kpis", "tok-ana")
	if recKPIs.Code != http.StatusOK {
		t.Fatalf("weekly-kpis status=%d body=%s", recKPIs.Code, recKPIs.Body.String())
	}
	var kpis domain.WeeklyKPIs
	if err := json.NewDecoder(recKPIs.Body).Decode(&kpis); err != nil {
		t.Fatalf("decode weekly-kpis: %v", err)
	}
	// Inventory value = 5*10 + 3*20 = $110.00; 90d COGS = 45*10 = $450.00 (5/day -> DOH = 22.00);
	// Gross margin = 45*(15-10) = $225.00 -> GMROI = 225/110 = 2.05; DeadStock = 1 ($60.00); CostCoverage = 100.00%.
	if kpis.DeadStockCount != 1 || kpis.DeadStockValue != "60.00" || kpis.CategoryAStockoutPct != "100.00" ||
		kpis.CostCoveragePct != "100.00" || kpis.DaysOfInventoryOnHand == nil || *kpis.DaysOfInventoryOnHand != "22.00" ||
		kpis.GMROI == nil || *kpis.GMROI != "2.05" {
		t.Fatalf("unexpected WeeklyKPIs: %+v", kpis)
	}

	// 4. ABC & Replenishment recommendations.
	recABC := doGet("/v1/analytics/abc?windowDays=90", "tok-ana")
	if recABC.Code != http.StatusOK {
		t.Fatalf("abc status=%d body=%s", recABC.Code, recABC.Body.String())
	}
	var abcRes domain.ABCClassificationResult
	if err := json.NewDecoder(recABC.Body).Decode(&abcRes); err != nil {
		t.Fatalf("decode abc: %v", err)
	}
	if abcRes.ClassACount != 1 || abcRes.ClassCCount != 1 || abcRes.TotalConsumptionValue != "675.00" {
		t.Fatalf("unexpected ABC result: %+v", abcRes)
	}

	recRep := doGet("/v1/analytics/replenishment-recommendations", "tok-ana")
	if recRep.Code != http.StatusOK {
		t.Fatalf("replenishment status=%d body=%s", recRep.Code, recRep.Body.String())
	}
	var repWrap struct {
		Items []domain.ReplenishmentRecommendation `json:"items"`
	}
	if err := json.NewDecoder(recRep.Body).Decode(&repWrap); err != nil {
		t.Fatalf("decode replenishment: %v", err)
	}
	if len(repWrap.Items) != 2 {
		t.Fatalf("expected 2 replenishment rows, got %d", len(repWrap.Items))
	}

	// 5. Secondary currency ("VES") item/movements are excluded from USD KPIs and ABC value sums.
	vesCost := "100.00"
	vesSale := "200.00"
	vesCurr := "VES"
	itemVES, err := itemSvc.Create(ctx, analyst, wsID, invapp.CreateItemInput{
		Name: "VES SKU", ItemKind: invdomain.ItemKindConsumable, Category: "FX", BaseUnit: invdomain.BaseUnitUnit,
		LastUnitCost: &vesCost, LastSalePrice: &vesSale, Currency: &vesCurr,
	})
	if err != nil {
		t.Fatalf("CreateItem VES: %v", err)
	}
	if _, err := movSvc.Record(ctx, analyst, wsID, invapp.RecordMovementInput{
		ItemID: itemVES.ID, LocationID: loc.ID, MovementKind: invdomain.MovementPurchaseIn, QtyDelta: 10,
	}); err != nil {
		t.Fatalf("purchase_in itemVES: %v", err)
	}
	if _, err := movSvc.Record(ctx, analyst, wsID, invapp.RecordMovementInput{
		ItemID: itemVES.ID, LocationID: loc.ID, MovementKind: invdomain.MovementSaleOut, QtyDelta: -5,
		UnitCost: &vesCost, UnitSalePrice: &vesSale, Currency: &vesCurr,
	}); err != nil {
		t.Fatalf("sale_out itemVES: %v", err)
	}
	recKPIsFX := doGet("/v1/analytics/weekly-kpis", "tok-ana")
	if recKPIsFX.Code != http.StatusOK {
		t.Fatalf("weekly-kpis FX status=%d body=%s", recKPIsFX.Code, recKPIsFX.Body.String())
	}
	var kpisFX domain.WeeklyKPIs
	if err := json.NewDecoder(recKPIsFX.Body).Decode(&kpisFX); err != nil {
		t.Fatalf("decode weekly-kpis FX: %v", err)
	}
	// USD DOH=22.00, GMROI=2.05, DeadStockValue=60.00 remain uncontaminated by VES amounts; CostCoverage drops to 2/3 (66.67%).
	if kpisFX.DeadStockValue != "60.00" || kpisFX.CostCoveragePct != "66.67" ||
		kpisFX.DaysOfInventoryOnHand == nil || *kpisFX.DaysOfInventoryOnHand != "22.00" ||
		kpisFX.GMROI == nil || *kpisFX.GMROI != "2.05" {
		t.Fatalf("VES contaminated USD KPIs: %+v", kpisFX)
	}
	recABCFX := doGet("/v1/analytics/abc?windowDays=90", "tok-ana")
	if recABCFX.Code != http.StatusOK {
		t.Fatalf("abc FX status=%d body=%s", recABCFX.Code, recABCFX.Body.String())
	}
	var abcFX domain.ABCClassificationResult
	if err := json.NewDecoder(recABCFX.Body).Decode(&abcFX); err != nil {
		t.Fatalf("decode abc FX: %v", err)
	}
	if abcFX.TotalConsumptionValue != "675.00" {
		t.Fatalf("VES contaminated ABC TotalConsumptionValue: got %q, want 675.00", abcFX.TotalConsumptionValue)
	}

	// 6. Isolated workspace with usage_out only (no sale_out) -> GMROI must be nil;
	// multi-location stock > math.MaxInt32 (3,000,000,000) succeeds without SQL int32 overflow.
	wsBulk := mustV7(t)
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspaces (id, name, time_zone, default_currency)
		VALUES ($1, 'Bulk Usage WS', 'UTC', 'USD')
	`, wsBulk); err != nil {
		t.Fatalf("seed wsBulk: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspace_members (id, workspace_id, user_id, role, inventory_read, inventory_use, inventory_manage, analytics_read)
		VALUES ($1, $2, $3, 'owner', 'granted', 'granted', 'granted', 'granted')
	`, mustV7(t), wsBulk, analystID); err != nil {
		t.Fatalf("seed wsBulk member: %v", err)
	}
	locU1, err := locSvc.Create(ctx, analyst, wsBulk, invapp.CreateLocationInput{
		Name: "Bulk 1", Code: "B-1", LocationType: invdomain.LocationTypeWarehouse,
	})
	if err != nil {
		t.Fatalf("CreateLocation B-1: %v", err)
	}
	locU2, err := locSvc.Create(ctx, analyst, wsBulk, invapp.CreateLocationInput{
		Name: "Bulk 2", Code: "B-2", LocationType: invdomain.LocationTypeWarehouse,
	})
	if err != nil {
		t.Fatalf("CreateLocation B-2: %v", err)
	}
	itemBulk, err := itemSvc.Create(ctx, analyst, wsBulk, invapp.CreateItemInput{
		Name: "Bulk Consumable", ItemKind: invdomain.ItemKindConsumable, Category: "Bulk", BaseUnit: invdomain.BaseUnitUnit,
		LastUnitCost: &costA, LastSalePrice: &saleA, Currency: &curr,
	})
	if err != nil {
		t.Fatalf("CreateItem Bulk: %v", err)
	}
	if _, err := movSvc.Record(ctx, analyst, wsBulk, invapp.RecordMovementInput{
		ItemID: itemBulk.ID, LocationID: locU1.ID, MovementKind: invdomain.MovementPurchaseIn, QtyDelta: 1500000000,
	}); err != nil {
		t.Fatalf("purchase_in Bulk loc1: %v", err)
	}
	if _, err := movSvc.Record(ctx, analyst, wsBulk, invapp.RecordMovementInput{
		ItemID: itemBulk.ID, LocationID: locU2.ID, MovementKind: invdomain.MovementPurchaseIn, QtyDelta: 1500000000,
	}); err != nil {
		t.Fatalf("purchase_in Bulk loc2: %v", err)
	}
	if _, err := movSvc.Record(ctx, analyst, wsBulk, invapp.RecordMovementInput{
		ItemID: itemBulk.ID, LocationID: locU1.ID, MovementKind: invdomain.MovementUsageOut, QtyDelta: -10,
		UnitCost: &costA, Currency: &curr,
	}); err != nil {
		t.Fatalf("usage_out Bulk: %v", err)
	}

	doGetBulk := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer tok-ana")
		req.Header.Set("X-Workspace-Id", wsBulk.String())
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	recBulkKPIs := doGetBulk("/v1/analytics/weekly-kpis")
	if recBulkKPIs.Code != http.StatusOK {
		t.Fatalf("bulk weekly-kpis status=%d body=%s", recBulkKPIs.Code, recBulkKPIs.Body.String())
	}
	var bulkKPIs domain.WeeklyKPIs
	if err := json.NewDecoder(recBulkKPIs.Body).Decode(&bulkKPIs); err != nil {
		t.Fatalf("decode bulk weekly-kpis: %v", err)
	}
	if bulkKPIs.GMROI != nil {
		t.Fatalf("expected nil GMROI when only usage_out exists, got %v", *bulkKPIs.GMROI)
	}
	recBulkRep := doGetBulk("/v1/analytics/replenishment-recommendations")
	if recBulkRep.Code != http.StatusOK {
		t.Fatalf("bulk replenishment status=%d body=%s", recBulkRep.Code, recBulkRep.Body.String())
	}
	var bulkRep struct {
		Items []domain.ReplenishmentRecommendation `json:"items"`
	}
	if err := json.NewDecoder(recBulkRep.Body).Decode(&bulkRep); err != nil {
		t.Fatalf("decode bulk replenishment: %v", err)
	}
	if len(bulkRep.Items) != 1 || bulkRep.Items[0].CurrentQty != 2999999990 {
		t.Fatalf("expected CurrentQty=2999999990 (>MaxInt32), got %+v", bulkRep.Items)
	}
}
