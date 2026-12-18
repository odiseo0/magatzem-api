package application_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	auditrepo "github.com/odiseo0/magatzem-api/internal/audit/repository"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	"github.com/odiseo0/magatzem-api/internal/inventory/application"
	"github.com/odiseo0/magatzem-api/internal/inventory/domain"
	"github.com/odiseo0/magatzem-api/internal/inventory/repository"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
	wsapp "github.com/odiseo0/magatzem-api/internal/workspaces/application"
	wsrepo "github.com/odiseo0/magatzem-api/internal/workspaces/repository"
)

type stubSyncAppender struct {
	calls []string
}

func (s *stubSyncAppender) AppendSyncChange(
	_ context.Context,
	_ db.DBTX,
	_ uuid.UUID,
	_, entityType string,
	entityID uuid.UUID,
	changeKind string,
	_ any,
	_ time.Time,
) (int64, error) {
	s.calls = append(s.calls, entityType+":"+changeKind+":"+entityID.String())
	return int64(len(s.calls)), nil
}

func TestEmitSyncChangeAndFlushOrder(t *testing.T) {
	ctx, collector, owns := application.WithDeferredSyncChanges(context.Background())
	if !owns {
		t.Fatal("expected top-level caller to own collector")
	}
	nestedCtx, nestedCollector, nestedOwns := application.WithDeferredSyncChanges(ctx)
	if nestedOwns || nestedCollector != collector {
		t.Fatal("expected nested WithDeferredSyncChanges to reuse existing collector")
	}

	stub := &stubSyncAppender{}
	wsID := mustV7(t)
	id1, id2, id3 := mustV7(t), mustV7(t), mustV7(t)
	now := time.Now().UTC()

	seq1, err := application.EmitSyncChange(nestedCtx, nil, stub, wsID, "inventory", "location", id1, "upsert", nil, now)
	if err != nil || seq1 != 0 || len(stub.calls) != 0 {
		t.Fatalf("expected deferred buffering without direct append, seq=%d calls=%d err=%v", seq1, len(stub.calls), err)
	}
	_, err = application.EmitSyncChange(nestedCtx, nil, stub, wsID, "inventory", "supplier", id2, "upsert", nil, now)
	if err != nil {
		t.Fatalf("EmitSyncChange supplier: %v", err)
	}
	spLen := collector.Len()
	_, err = application.EmitSyncChange(nestedCtx, nil, stub, wsID, "inventory", "item", id3, "upsert", nil, now)
	if err != nil {
		t.Fatalf("EmitSyncChange item: %v", err)
	}
	// Simulate savepoint rollback of third entry.
	collector.Truncate(spLen)

	maxSeq, err := application.FlushDeferredSyncChanges(ctx, nil, stub, collector)
	if err != nil || maxSeq != 2 || len(stub.calls) != 2 {
		t.Fatalf("unexpected flush result: maxSeq=%d calls=%v err=%v", maxSeq, stub.calls, err)
	}
	if stub.calls[0] != "location:upsert:"+id1.String() || stub.calls[1] != "supplier:upsert:"+id2.String() {
		t.Fatalf("unexpected flush order: %v", stub.calls)
	}
}

func TestMasterServicesRespectDeferredSyncCollectorInTx(t *testing.T) {
	pool, ctx := openInvTestPool(t)
	auditRepo := auditrepo.NewPostgresRepository()
	repo := repository.NewPostgresRepository()
	wsSvc := wsapp.NewService(pool, wsrepo.NewPostgresRepository(), auditRepo)

	locSvc := application.NewLocationService(pool, repo, auditRepo, wsSvc)
	supSvc := application.NewSupplierService(pool, repo, auditRepo, wsSvc)
	itemSvc := application.NewItemService(pool, repo, auditRepo, wsSvc)

	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	locSvc.WithClock(func() time.Time { return now })
	supSvc.WithClock(func() time.Time { return now })
	itemSvc.WithClock(func() time.Time { return now })

	userID := mustV7(t)
	wsID := mustV7(t)
	cleanupInventoryTestRows(t, pool, []uuid.UUID{wsID}, []uuid.UUID{userID})

	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.users (id, email, full_name, password_hash, status)
		VALUES ($1, $2, 'Sync Defer Tester', 'hash', 'active')
	`, userID, "sync-defer-"+userID.String()+"@magatzem.test"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspaces (id, name, time_zone, default_currency)
		VALUES ($1, 'Sync Defer WS', 'UTC', 'EUR')
	`, wsID); err != nil {
		t.Fatalf("insert workspace: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspace_members (id, workspace_id, user_id, role, inventory_read, inventory_use, inventory_manage, analytics_read, status)
		VALUES ($1, $2, $3, 'owner', 'granted', 'granted', 'granted', 'granted', 'active')
	`, mustV7(t), wsID, userID); err != nil {
		t.Fatalf("insert member: %v", err)
	}

	principal := authdomain.Principal{Kind: authdomain.PrincipalUser, UserID: userID}

	var entityOrder []string
	if err := db.WithTx(ctx, pool, func(ctx context.Context, tx db.DBTX) error {
		defCtx, collector, _ := application.WithDeferredSyncChanges(ctx)

		loc, seq, err := locSvc.CreateTx(defCtx, tx, principal, wsID, application.CreateLocationInput{
			Name:         "Almacén Central",
			Code:         "ALM-CENT",
			LocationType: domain.LocationTypeWarehouse,
		})
		if err != nil {
			return err
		}
		if seq != 0 || collector.Len() != 1 {
			t.Fatalf("expected deferred location sync seq=0 len=1, got seq=%d len=%d", seq, collector.Len())
		}

		sup, seq, err := supSvc.CreateTx(defCtx, tx, principal, wsID, application.CreateSupplierInput{
			Name: "Proveedor Defer",
		})
		if err != nil {
			return err
		}
		if seq != 0 || collector.Len() != 2 {
			t.Fatalf("expected deferred supplier sync seq=0 len=2, got seq=%d len=%d", seq, collector.Len())
		}

		item, seq, err := itemSvc.CreateTx(defCtx, tx, principal, wsID, application.CreateItemInput{
			Name:                "Guante Defer",
			ItemKind:            domain.ItemKindConsumable,
			Category:            "EPP",
			BaseUnit:            domain.BaseUnitBox,
			PreferredSupplierID: &sup.ID,
			DefaultLocationID:   &loc.ID,
		})
		if err != nil {
			return err
		}
		if seq != 0 || collector.Len() != 3 {
			t.Fatalf("expected deferred item sync seq=0 len=3, got seq=%d len=%d", seq, collector.Len())
		}

		_, seq, err = itemSvc.UpsertItemUOMTx(defCtx, tx, principal, wsID, item.Item.ID, application.UpsertItemUOMInput{
			UOMCode:      "CAJA6",
			UOMLabel:     "Caja 6",
			FactorToBase: 6,
			UsageRole:    domain.UOMUsageRolePurchase,
		})
		if err != nil {
			return err
		}
		if seq != 0 || collector.Len() != 4 {
			t.Fatalf("expected deferred uom sync seq=0 len=4, got seq=%d len=%d", seq, collector.Len())
		}

		// Zero rows written to sync_change_log until FlushDeferredSyncChanges executes!
		var preFlushCount int
		if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM magatzem.sync_change_log WHERE workspace_id = $1`, wsID).Scan(&preFlushCount); err != nil {
			return err
		}
		if preFlushCount != 0 {
			t.Fatalf("expected 0 sync_change_log rows before flush, got %d", preFlushCount)
		}

		maxSeq, err := application.FlushDeferredSyncChanges(defCtx, tx, repo, collector)
		if err != nil || maxSeq == 0 {
			return err
		}

		rows, err := tx.Query(ctx, `
			SELECT entity_type
			FROM magatzem.sync_change_log
			WHERE workspace_id = $1
			ORDER BY seq ASC
		`, wsID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var et string
			if err := rows.Scan(&et); err != nil {
				return err
			}
			entityOrder = append(entityOrder, et)
		}
		return rows.Err()
	}); err != nil {
		t.Fatalf("deferred sync tx: %v", err)
	}

	want := []string{"location", "supplier", "item", "item_uom"}
	if len(entityOrder) != len(want) {
		t.Fatalf("expected %v, got %v", want, entityOrder)
	}
	for i := range want {
		if entityOrder[i] != want[i] {
			t.Fatalf("order[%d] = %q, want %q (full=%v)", i, entityOrder[i], want[i], entityOrder)
		}
	}
}
