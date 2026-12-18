package domain

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestValidateChangesQuery(t *testing.T) {
	limit, aud, err := ValidateChangesQuery(0, 0, "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if limit != DefaultChangesLimit || aud != "" {
		t.Fatalf("got limit=%d aud=%q, want %d and empty", limit, aud, DefaultChangesLimit)
	}

	limit, aud, err = ValidateChangesQuery(12, 50, " members ")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if limit != 50 || aud != AudienceMembers {
		t.Fatalf("got limit=%d aud=%q, want 50 and members", limit, aud)
	}

	for _, tc := range []struct {
		name     string
		cursor   int64
		limit    int
		audience string
	}{
		{name: "negative cursor", cursor: -1, limit: 10},
		{name: "negative limit", cursor: 0, limit: -5},
		{name: "limit too large", cursor: 0, limit: MaxChangesLimit + 1},
		{name: "bad audience", cursor: 0, limit: 10, audience: "admin"},
		{name: "nul in audience", cursor: 0, limit: 10, audience: "inv\x00"},
	} {
		_, _, err := ValidateChangesQuery(tc.cursor, tc.limit, tc.audience)
		if !errors.Is(err, ErrValidation) {
			t.Errorf("%s: got %v, want ErrValidation", tc.name, err)
		}
		if err != nil && strings.Contains(err.Error(), "inventory validation error") {
			t.Errorf("%s: error leaked internal prefix: %q", tc.name, err.Error())
		}
	}
}

func TestValidateOperationsBatch(t *testing.T) {
	opID := uuid.Must(uuid.NewV7())
	now := time.Now().UTC()

	dev, err := ValidateOperationsBatch(" dev_win_01 ", []OperationEnvelope{
		{
			OperationID: opID,
			Action:      " RecordMovement ",
			OccurredAt:  &now,
			Payload:     json.RawMessage(`{"qtyDelta":-1}`),
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if dev != "dev_win_01" {
		t.Fatalf("deviceId=%q, want dev_win_01", dev)
	}

	if _, err := ValidateOperationsBatch("dev\n01", []OperationEnvelope{
		{OperationID: opID, Action: "CreateLocation", Payload: json.RawMessage(`{}`)},
	}); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected control char error, got %v", err)
	}

	if _, err := ValidateOperationsBatch("dev\x0001", []OperationEnvelope{
		{OperationID: opID, Action: "CreateLocation", Payload: json.RawMessage(`{}`)},
	}); !errors.Is(err, ErrValidation) || strings.Contains(err.Error(), "inventory validation error") {
		t.Fatalf("expected sanitized validation error on NUL deviceId, got %v", err)
	}

	if _, err := ValidateOperationsBatch("dev", nil); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected empty batch error, got %v", err)
	}

	v4 := uuid.New()
	if _, err := ValidateOperationsBatch("dev", []OperationEnvelope{
		{OperationID: v4, Action: "CreateLocation", Payload: json.RawMessage(`{}`)},
	}); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected non-v7 error, got %v", err)
	}

	if _, err := ValidateOperationsBatch("dev", []OperationEnvelope{
		{OperationID: opID, Action: "CreateLocation", Payload: json.RawMessage(`[]`)},
	}); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected non-object payload error, got %v", err)
	}
}

func TestActionClassifiers(t *testing.T) {
	if !IsSupportedPhase1Action(ActionUpsertItemUom) || !IsSupportedPhase1Action(ActionReleaseBatch) {
		t.Fatal("expected Phase 1 actions to be supported")
	}
	for _, act := range []string{
		ActionApplyStarterTemplate, ActionSubmitCycleCount, ActionCreateIncident,
		ActionResolveIncident, ActionUpsertRestockOrder, ActionSendRestockOrder,
		ActionReceiveRestockOrder, ActionRegisterRfidTag, ActionUpdateRfidTag,
	} {
		if !IsSupportedSyncAction(act) {
			t.Fatalf("expected Phase 2 sync action %q to be supported", act)
		}
		if IsOnlineOnlyAction(act) {
			t.Fatalf("Phase 2 batch action %q must not be online-only", act)
		}
	}
	if IsSupportedPhase1Action(ActionSetMemberPermissions) || IsSupportedSyncAction(ActionIngestRfidScanSession) {
		t.Fatal("online-only actions must not be supported in sync/operations")
	}
	if !IsOnlineOnlyAction(ActionSetMemberPermissions) || !IsOnlineOnlyAction(ActionCreateIntegrationToken) ||
		!IsOnlineOnlyAction(ActionRevokeIntegrationToken) || !IsOnlineOnlyAction(ActionResolveEscalatedSyncConflict) ||
		!IsOnlineOnlyAction(ActionIngestRfidScanSession) {
		t.Fatal("expected all 5 online-only actions to be flagged")
	}
}
