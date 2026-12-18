package repository_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/odiseo0/magatzem-api/internal/media/domain"
	"github.com/odiseo0/magatzem-api/internal/media/repository"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
	"github.com/odiseo0/magatzem-api/internal/platform/dbtest"
)

func mustV7(t *testing.T) uuid.UUID {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("uuid.NewV7: %v", err)
	}
	return id
}

func TestMediaRepositoryLifecycleAndWorkspaceIsolation(t *testing.T) {
	pool, ctx := dbtest.OpenEphemeralDB(t, 4)

	ws1 := mustV7(t)
	ws2 := mustV7(t)
	userID := mustV7(t)
	mediaID := mustV7(t)
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)

	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.users (id, auth_issuer, external_subject, email, password_hash, full_name, status)
		VALUES ($1, 'https://auth.test/', 'sub-media-repo', 'media-repo@magatzem.test', NULL, 'Media Repo', 'active')
	`, userID); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO magatzem.workspaces (id, name, time_zone, default_currency)
		VALUES ($1, 'WS1', 'UTC', 'USD'), ($2, 'WS2', 'UTC', 'USD')
	`, ws1, ws2); err != nil {
		t.Fatalf("seed workspaces: %v", err)
	}

	repo := repository.NewPostgresRepository()
	key, err := domain.BuildObjectKey(ws1, mediaID, domain.PurposeItemPhoto, "image/webp", now)
	if err != nil {
		t.Fatalf("BuildObjectKey: %v", err)
	}

	var inserted domain.Asset
	err = db.WithTx(ctx, pool, func(ctx context.Context, tx db.DBTX) error {
		var err error
		inserted, err = repo.InsertPending(ctx, tx, domain.Asset{
			ID:              mediaID,
			WorkspaceID:     ws1,
			Bucket:          "magatzem-media",
			ObjectKey:       key,
			Purpose:         domain.PurposeItemPhoto,
			MimeType:        "image/webp",
			ByteSize:        12345,
			Status:          domain.StatusPendingUpload,
			CreatedByUserID: userID,
			CreatedAt:       now,
		})
		return err
	})
	if err != nil {
		t.Fatalf("InsertPending: %v", err)
	}
	if inserted.Status != domain.StatusPendingUpload {
		t.Fatalf("status = %q, want pending_upload", inserted.Status)
	}

	// Duplicate ID/key returns ErrConflict.
	err = db.WithTx(ctx, pool, func(ctx context.Context, tx db.DBTX) error {
		_, err := repo.InsertPending(ctx, tx, inserted)
		return err
	})
	if !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("duplicate InsertPending err = %v, want ErrConflict", err)
	}

	// Not ready yet.
	ready, err := repo.IsReady(ctx, pool, ws1, mediaID)
	if err != nil || ready {
		t.Fatalf("expected IsReady=false while pending, got (%v, %v)", ready, err)
	}

	// Cross-workspace lookup returns ErrNoRows.
	if _, err := repo.GetByID(ctx, pool, ws2, mediaID); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("cross-workspace GetByID err = %v, want ErrNoRows", err)
	}

	// Transition pending_upload -> ready inside TX.
	var readyAsset domain.Asset
	confirmTime := now.Add(time.Minute)
	err = db.WithTx(ctx, pool, func(ctx context.Context, tx db.DBTX) error {
		locked, err := repo.GetByIDForUpdate(ctx, tx, ws1, mediaID)
		if err != nil {
			return err
		}
		if locked.Status != domain.StatusPendingUpload {
			t.Fatalf("expected pending_upload before MarkReady, got %q", locked.Status)
		}
		readyAsset, err = repo.MarkReady(ctx, tx, ws1, mediaID, confirmTime, 12345, "image/webp")
		return err
	})
	if err != nil {
		t.Fatalf("MarkReady: %v", err)
	}
	if readyAsset.Status != domain.StatusReady || readyAsset.ConfirmedAt == nil {
		t.Fatalf("unexpected ready asset: %+v", readyAsset)
	}

	ready, err = repo.IsReady(ctx, pool, ws1, mediaID)
	if err != nil || !ready {
		t.Fatalf("expected IsReady=true after MarkReady, got (%v, %v)", ready, err)
	}
	readyCross, err := repo.IsReady(ctx, pool, ws2, mediaID)
	if err != nil || readyCross {
		t.Fatalf("expected cross-workspace IsReady=false, got (%v, %v)", readyCross, err)
	}

	// IsReadyWithPurposes enforces exact purpose matching.
	matchPhoto, err := repo.IsReadyWithPurposes(ctx, pool, ws1, mediaID, []domain.Purpose{domain.PurposeItemPhoto})
	if err != nil || !matchPhoto {
		t.Fatalf("expected IsReadyWithPurposes(item_photo)=true, got (%v, %v)", matchPhoto, err)
	}
	matchImport, err := repo.IsReadyWithPurposes(ctx, pool, ws1, mediaID, []domain.Purpose{domain.PurposeImportFile})
	if err != nil || matchImport {
		t.Fatalf("expected IsReadyWithPurposes(import_file)=false, got (%v, %v)", matchImport, err)
	}

	// InsertReady + MarkDeleted for server-generated export_report.
	expID := mustV7(t)
	expKey, err := domain.BuildObjectKey(ws1, expID, domain.PurposeExportReport, "application/pdf", now)
	if err != nil {
		t.Fatalf("BuildObjectKey export_report: %v", err)
	}
	var expAsset domain.Asset
	err = db.WithTx(ctx, pool, func(ctx context.Context, tx db.DBTX) error {
		var err error
		expAsset, err = repo.InsertReady(ctx, tx, domain.Asset{
			ID:              expID,
			WorkspaceID:     ws1,
			Bucket:          "magatzem-media",
			ObjectKey:       expKey,
			Purpose:         domain.PurposeExportReport,
			MimeType:        "application/pdf",
			ByteSize:        4096,
			Status:          domain.StatusReady,
			CreatedByUserID: userID,
			CreatedAt:       now,
		})
		return err
	})
	if err != nil || expAsset.Status != domain.StatusReady || expAsset.ConfirmedAt == nil {
		t.Fatalf("InsertReady failed: asset=%+v err=%v", expAsset, err)
	}

	err = db.WithTx(ctx, pool, func(ctx context.Context, tx db.DBTX) error {
		deleted, err := repo.MarkDeleted(ctx, tx, ws1, expID, now.Add(2*time.Minute))
		if err != nil {
			return err
		}
		if deleted.Status != domain.StatusDeleted {
			t.Fatalf("expected status=deleted, got %q", deleted.Status)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("MarkDeleted: %v", err)
	}
	readyAfterDel, err := repo.IsReadyWithPurposes(ctx, pool, ws1, expID, []domain.Purpose{domain.PurposeExportReport})
	if err != nil || readyAfterDel {
		t.Fatalf("expected deleted asset ready=false, got (%v, %v)", readyAfterDel, err)
	}
}
