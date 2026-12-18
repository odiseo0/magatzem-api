package contracts

import (
	syncdomain "github.com/odiseo0/magatzem-api/internal/sync/domain"
	wsdomain "github.com/odiseo0/magatzem-api/internal/workspaces/domain"
)

const (
	SyncModeOfflineAndOnline = "offline_and_online"
	SyncModeOnlineOnly       = "online_only"
)

// SyncBatchLimits documents server-enforced sync batch and delta-pagination bounds.
type SyncBatchLimits struct {
	MaxBatchOperations  int `json:"maxBatchOperations"`
	MaxDeviceIDBytes    int `json:"maxDeviceIdBytes"`
	DefaultChangesLimit int `json:"defaultChangesLimit"`
	MaxChangesLimit     int `json:"maxChangesLimit"`
}

// SyncOperationSpec documents a single action from docs/api-v1.md §3.
type SyncOperationSpec struct {
	Action              string   `json:"action"`
	Mode                string   `json:"mode"`
	ImplementedInPhase  int      `json:"implementedInPhase"`
	SyncBatchSupported  bool     `json:"syncBatchSupported"`
	RequiredPermissions []string `json:"requiredPermissions"`
	RequiredScopes      []string `json:"requiredScopes"`
	PayloadSchemaRef    string   `json:"payloadSchemaRef,omitempty"`
	ConflictNotes       string   `json:"conflictNotes"`
}

// SyncOperationsCatalog is the deterministic JSON representation of contracts/api-v1/sync-operations.json.
type SyncOperationsCatalog struct {
	ContractVersion string              `json:"contractVersion"`
	BatchLimits     SyncBatchLimits     `json:"batchLimits"`
	Operations      []SyncOperationSpec `json:"operations"`
}

// BuildSyncOperationsCatalog builds the authoritative sync operation catalog aligned with docs/api-v1.md §3.
func BuildSyncOperationsCatalog() SyncOperationsCatalog {
	return SyncOperationsCatalog{
		ContractVersion: ContractVersion,
		BatchLimits: SyncBatchLimits{
			MaxBatchOperations:  syncdomain.MaxBatchOperations,
			MaxDeviceIDBytes:    syncdomain.MaxDeviceIDBytes,
			DefaultChangesLimit: syncdomain.DefaultChangesLimit,
			MaxChangesLimit:     syncdomain.MaxChangesLimit,
		},
		Operations: []SyncOperationSpec{
			{
				Action:              syncdomain.ActionCreateLocation,
				Mode:                SyncModeOfflineAndOnline,
				ImplementedInPhase:  1,
				SyncBatchSupported:  true,
				RequiredPermissions: []string{wsdomain.PermInventoryManage},
				RequiredScopes:      []string{wsdomain.ScopeInventoryManage},
				PayloadSchemaRef:    "schemas.json#/$defs/SyncCreateLocationPayload",
				ConflictNotes:       "Valida unicidad de code/qrToken/rfidEpc y jerarquía máx. 64 niveles sin ciclos.",
			},
			{
				Action:              syncdomain.ActionUpdateLocation,
				Mode:                SyncModeOfflineAndOnline,
				ImplementedInPhase:  1,
				SyncBatchSupported:  true,
				RequiredPermissions: []string{wsdomain.PermInventoryManage},
				RequiredScopes:      []string{wsdomain.ScopeInventoryManage},
				PayloadSchemaRef:    "schemas.json#/$defs/SyncUpdateLocationPayload",
				ConflictNotes:       "Requiere expectedVersion; devuelve VERSION_CONFLICT ante desfase de versión.",
			},
			{
				Action:              syncdomain.ActionCreateSupplier,
				Mode:                SyncModeOfflineAndOnline,
				ImplementedInPhase:  1,
				SyncBatchSupported:  true,
				RequiredPermissions: []string{wsdomain.PermInventoryManage},
				RequiredScopes:      []string{wsdomain.ScopeInventoryManage},
				PayloadSchemaRef:    "schemas.json#/$defs/SyncCreateSupplierPayload",
				ConflictNotes:       "Valida unicidad de nombre por workspace.",
			},
			{
				Action:              syncdomain.ActionUpdateSupplier,
				Mode:                SyncModeOfflineAndOnline,
				ImplementedInPhase:  1,
				SyncBatchSupported:  true,
				RequiredPermissions: []string{wsdomain.PermInventoryManage},
				RequiredScopes:      []string{wsdomain.ScopeInventoryManage},
				PayloadSchemaRef:    "schemas.json#/$defs/SyncUpdateSupplierPayload",
				ConflictNotes:       "Requiere expectedVersion; devuelve VERSION_CONFLICT ante desfase de versión.",
			},
			{
				Action:              syncdomain.ActionCreateItem,
				Mode:                SyncModeOfflineAndOnline,
				ImplementedInPhase:  1,
				SyncBatchSupported:  true,
				RequiredPermissions: []string{wsdomain.PermInventoryManage},
				RequiredScopes:      []string{wsdomain.ScopeInventoryManage},
				PayloadSchemaRef:    "schemas.json#/$defs/SyncCreateItemPayload",
				ConflictNotes:       "Si incluye photoMediaId, depende en outbox de confirmar la subida en Garage (MEDIA_NOT_CONFIRMED).",
			},
			{
				Action:              syncdomain.ActionUpdateItem,
				Mode:                SyncModeOfflineAndOnline,
				ImplementedInPhase:  1,
				SyncBatchSupported:  true,
				RequiredPermissions: []string{wsdomain.PermInventoryManage},
				RequiredScopes:      []string{wsdomain.ScopeInventoryManage},
				PayloadSchemaRef:    "schemas.json#/$defs/SyncUpdateItemPayload",
				ConflictNotes:       "Requiere expectedVersion; impide cambiar itemKind si ya existen lotes o movimientos.",
			},
			{
				Action:              syncdomain.ActionUpsertItemUom,
				Mode:                SyncModeOfflineAndOnline,
				ImplementedInPhase:  1,
				SyncBatchSupported:  true,
				RequiredPermissions: []string{wsdomain.PermInventoryManage},
				RequiredScopes:      []string{wsdomain.ScopeInventoryManage},
				PayloadSchemaRef:    "schemas.json#/$defs/SyncUpsertItemUomPayload",
				ConflictNotes:       "Soporta expectedVersion opcional y unicidad case-insensitive de uomCode por item.",
			},
			{
				Action:              syncdomain.ActionApplyStarterTemplate,
				Mode:                SyncModeOfflineAndOnline,
				ImplementedInPhase:  2,
				SyncBatchSupported:  true,
				RequiredPermissions: []string{wsdomain.PermInventoryManage},
				RequiredScopes:      []string{wsdomain.ScopeInventoryManage},
				PayloadSchemaRef:    "schemas.json#/$defs/SyncApplyStarterTemplatePayload",
				ConflictNotes:       "Idempotente vía templateItemCode (Fase 2).",
			},
			{
				Action:              syncdomain.ActionRecordMovement,
				Mode:                SyncModeOfflineAndOnline,
				ImplementedInPhase:  1,
				SyncBatchSupported:  true,
				RequiredPermissions: []string{wsdomain.PermInventoryUse, wsdomain.PermInventoryManage},
				RequiredScopes:      []string{wsdomain.ScopeInventoryUse, wsdomain.ScopeInventoryManage},
				PayloadSchemaRef:    "schemas.json#/$defs/SyncRecordMovementPayload",
				ConflictNotes:       "Basado en qtyDelta + FOR UPDATE + FEFO; si provoca saldo < 0 responde conflict (INSUFFICIENT_STOCK). Mermas/ajustes/cambios de activo requieren inventory_manage.",
			},
			{
				Action:              syncdomain.ActionSubmitCycleCount,
				Mode:                SyncModeOfflineAndOnline,
				ImplementedInPhase:  2,
				SyncBatchSupported:  true,
				RequiredPermissions: []string{wsdomain.PermInventoryUse},
				RequiredScopes:      []string{},
				PayloadSchemaRef:    "schemas.json#/$defs/SyncSubmitCycleCountPayload",
				ConflictNotes:       "Solo actor humano; bloquea sobrante sin lote en expirable_consumable con BATCH_REQUIRED_FOR_POSITIVE_ADJUSTMENT (Fase 2).",
			},
			{
				Action:              syncdomain.ActionQuarantineBatch,
				Mode:                SyncModeOfflineAndOnline,
				ImplementedInPhase:  1,
				SyncBatchSupported:  true,
				RequiredPermissions: []string{wsdomain.PermInventoryManage},
				RequiredScopes:      []string{wsdomain.ScopeInventoryManage},
				PayloadSchemaRef:    "schemas.json#/$defs/SyncQuarantineBatchPayload",
				ConflictNotes:       "Requiere expectedVersion y quarantineReason obligatorio sobre lotes no agotados ni en cuarentena.",
			},
			{
				Action:              syncdomain.ActionReleaseBatch,
				Mode:                SyncModeOfflineAndOnline,
				ImplementedInPhase:  1,
				SyncBatchSupported:  true,
				RequiredPermissions: []string{wsdomain.PermInventoryManage},
				RequiredScopes:      []string{wsdomain.ScopeInventoryManage},
				PayloadSchemaRef:    "schemas.json#/$defs/SyncReleaseBatchPayload",
				ConflictNotes:       "Requiere expectedVersion y rechaza lotes vencidos con EXPIRED_BATCH_BLOCKED.",
			},
			{
				Action:              syncdomain.ActionCreateIncident,
				Mode:                SyncModeOfflineAndOnline,
				ImplementedInPhase:  2,
				SyncBatchSupported:  true,
				RequiredPermissions: []string{wsdomain.PermInventoryUse},
				RequiredScopes:      []string{wsdomain.ScopeInventoryUse},
				PayloadSchemaRef:    "schemas.json#/$defs/SyncCreateIncidentPayload",
				ConflictNotes:       "Soporta photoMediaId pendiente de subida (Fase 2).",
			},
			{
				Action:              syncdomain.ActionResolveIncident,
				Mode:                SyncModeOfflineAndOnline,
				ImplementedInPhase:  2,
				SyncBatchSupported:  true,
				RequiredPermissions: []string{wsdomain.PermInventoryManage},
				RequiredScopes:      []string{wsdomain.ScopeInventoryManage},
				PayloadSchemaRef:    "schemas.json#/$defs/SyncResolveIncidentPayload",
				ConflictNotes:       "Marca incidencia como resolved o dismissed (Fase 2).",
			},
			{
				Action:              syncdomain.ActionUpsertRestockOrder,
				Mode:                SyncModeOfflineAndOnline,
				ImplementedInPhase:  2,
				SyncBatchSupported:  true,
				RequiredPermissions: []string{wsdomain.PermInventoryManage},
				RequiredScopes:      []string{},
				PayloadSchemaRef:    "schemas.json#/$defs/SyncUpsertRestockOrderPayload",
				ConflictNotes:       "Solo actor humano; gestión de órdenes de reposición con blindReceiving (Fase 2).",
			},
			{
				Action:              syncdomain.ActionSendRestockOrder,
				Mode:                SyncModeOfflineAndOnline,
				ImplementedInPhase:  2,
				SyncBatchSupported:  true,
				RequiredPermissions: []string{wsdomain.PermInventoryManage},
				RequiredScopes:      []string{},
				PayloadSchemaRef:    "schemas.json#/$defs/SyncSendRestockOrderPayload",
				ConflictNotes:       "Solo actor humano; marca orden como sent y registra orderedAt (Fase 2).",
			},
			{
				Action:              syncdomain.ActionReceiveRestockOrder,
				Mode:                SyncModeOfflineAndOnline,
				ImplementedInPhase:  2,
				SyncBatchSupported:  true,
				RequiredPermissions: []string{wsdomain.PermInventoryUse},
				RequiredScopes:      []string{},
				PayloadSchemaRef:    "schemas.json#/$defs/SyncReceiveRestockOrderPayload",
				ConflictNotes:       "Solo actor humano; soporta recepción a ciegas offline con conciliación al sincronizar (Fase 2).",
			},
			{
				Action:              syncdomain.ActionRegisterRfidTag,
				Mode:                SyncModeOfflineAndOnline,
				ImplementedInPhase:  2,
				SyncBatchSupported:  true,
				RequiredPermissions: []string{wsdomain.PermInventoryManage},
				RequiredScopes:      []string{wsdomain.ScopeInventoryManage},
				PayloadSchemaRef:    "schemas.json#/$defs/SyncRegisterRfidTagPayload",
				ConflictNotes:       "Valida unicidad de epc/tid con DUPLICATE_EPC (Fase 2).",
			},
			{
				Action:              syncdomain.ActionUpdateRfidTag,
				Mode:                SyncModeOfflineAndOnline,
				ImplementedInPhase:  2,
				SyncBatchSupported:  true,
				RequiredPermissions: []string{wsdomain.PermInventoryManage},
				RequiredScopes:      []string{wsdomain.ScopeInventoryManage},
				PayloadSchemaRef:    "schemas.json#/$defs/SyncUpdateRfidTagPayload",
				ConflictNotes:       "Requiere expectedVersion sobre la etiqueta RFID (Fase 2).",
			},
			{
				Action:              syncdomain.ActionIngestRfidScanSession,
				Mode:                SyncModeOnlineOnly,
				ImplementedInPhase:  2,
				SyncBatchSupported:  false,
				RequiredPermissions: []string{wsdomain.PermInventoryUse},
				RequiredScopes:      []string{wsdomain.ScopeInventoryUse, wsdomain.ScopeRFIDIngest},
				ConflictNotes:       "Endpoint dedicado POST /v1/rfid/scan-sessions; deduplicación de ráfagas + incidencias unknown_rfid_tag.",
			},
			{
				Action:              syncdomain.ActionSetMemberPermissions,
				Mode:                SyncModeOnlineOnly,
				ImplementedInPhase:  1,
				SyncBatchSupported:  false,
				RequiredPermissions: []string{"owner"},
				RequiredScopes:      []string{},
				ConflictNotes:       "Online-only vía PUT /v1/workspace/members/{userId}/permissions; emite evento en sync_change_log (members).",
			},
			{
				Action:              syncdomain.ActionCreateIntegrationToken,
				Mode:                SyncModeOnlineOnly,
				ImplementedInPhase:  1,
				SyncBatchSupported:  false,
				RequiredPermissions: []string{"owner"},
				RequiredScopes:      []string{},
				ConflictNotes:       "Online-only vía POST /v1/integration-tokens; gestión de credenciales externas.",
			},
			{
				Action:              syncdomain.ActionRevokeIntegrationToken,
				Mode:                SyncModeOnlineOnly,
				ImplementedInPhase:  1,
				SyncBatchSupported:  false,
				RequiredPermissions: []string{"owner"},
				RequiredScopes:      []string{},
				ConflictNotes:       "Online-only vía DELETE /v1/integration-tokens/{tokenId}.",
			},
			{
				Action:              syncdomain.ActionResolveEscalatedSyncConflict,
				Mode:                SyncModeOnlineOnly,
				ImplementedInPhase:  2,
				SyncBatchSupported:  false,
				RequiredPermissions: []string{wsdomain.PermInventoryManage},
				RequiredScopes:      []string{},
				ConflictNotes:       "Online-only y solo actor humano; requiere lectura viva de servidor antes de reintentar o descartar.",
			},
		},
	}
}
