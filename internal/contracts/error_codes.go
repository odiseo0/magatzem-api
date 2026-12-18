package contracts

import "github.com/odiseo0/magatzem-api/internal/platform/httputil"

const ContractVersion = "1.0.0"

// ErrorCodeSpec documents a canonical API v1 error code, its HTTP status codes,
// and its sync receipt classification when applicable.
type ErrorCodeSpec struct {
	Code              string `json:"code"`
	HTTPStatuses      []int  `json:"httpStatuses"`
	SyncReceiptStatus string `json:"syncReceiptStatus,omitempty"`
	Description       string `json:"description"`
}

// ErrorCodesCatalog is the deterministic JSON representation of contracts/api-v1/error-codes.json.
type ErrorCodesCatalog struct {
	ContractVersion   string          `json:"contractVersion"`
	EnvelopeSchemaRef string          `json:"envelopeSchemaRef"`
	Codes             []ErrorCodeSpec `json:"codes"`
	FallbackCode      ErrorCodeSpec   `json:"fallbackCode"`
}

// BuildErrorCodesCatalog builds the authoritative error code catalog aligned with docs/api-v1.md §1.1.
func BuildErrorCodesCatalog() ErrorCodesCatalog {
	return ErrorCodesCatalog{
		ContractVersion:   ContractVersion,
		EnvelopeSchemaRef: "schemas.json#/$defs/ErrorEnvelope",
		Codes: []ErrorCodeSpec{
			{
				Code:              httputil.CodeValidationError,
				HTTPStatuses:      []int{400, 422},
				SyncReceiptStatus: "rejected",
				Description:       "Payload inválido, tipos incorrectos o regla de dominio incumplida.",
			},
			{
				Code:         httputil.CodeUnauthorized,
				HTTPStatuses: []int{401},
				Description:  "Token ausente, expirado o revocado.",
			},
			{
				Code:              httputil.CodeForbiddenPermission,
				HTTPStatuses:      []int{403},
				SyncReceiptStatus: "rejected",
				Description:       "El usuario o integration_token carece del permiso o scope requerido.",
			},
			{
				Code:              httputil.CodeNotFound,
				HTTPStatuses:      []int{404},
				SyncReceiptStatus: "rejected",
				Description:       "Recurso inexistente dentro del workspace.",
			},
			{
				Code:              httputil.CodeVersionConflict,
				HTTPStatuses:      []int{409},
				SyncReceiptStatus: "conflict",
				Description:       "expectedVersion no coincide con versión actual en servidor.",
			},
			{
				Code:              httputil.CodeInsufficientStock,
				HTTPStatuses:      []int{409},
				SyncReceiptStatus: "conflict",
				Description:       "El movimiento dejaría saldo negativo en stock_balances o batches.",
			},
			{
				Code:              httputil.CodeExpiredBatchBlocked,
				HTTPStatuses:      []int{409},
				SyncReceiptStatus: "conflict",
				Description:       "Intento de uso sobre un lote vencido.",
			},
			{
				Code:              httputil.CodeQuarantinedBatchBlocked,
				HTTPStatuses:      []int{409},
				SyncReceiptStatus: "conflict",
				Description:       "Intento de uso sobre un lote en cuarentena.",
			},
			{
				Code:              httputil.CodeBatchRequiredPositiveAdjust,
				HTTPStatuses:      []int{422},
				SyncReceiptStatus: "rejected",
				Description:       "Sobrante físico (delta > 0) en artículo expirable_consumable durante conteo cíclico; exige ingreso con lote y vencimiento.",
			},
			{
				Code:              httputil.CodeDuplicateEPC,
				HTTPStatuses:      []int{409},
				SyncReceiptStatus: "rejected",
				Description:       "El epc o tid ya está asignado a una etiqueta activa en el workspace.",
			},
			{
				Code:         httputil.CodeUnknownRFIDTag,
				HTTPStatuses: []int{422},
				Description:  "Etiqueta RFID no registrada (en scan-sessions se registra como incidencia sin abortar la sesión).",
			},
			{
				Code:              httputil.CodeMediaNotConfirmed,
				HTTPStatuses:      []int{409},
				SyncReceiptStatus: "rejected",
				Description:       "El mediaId referenciado no existe o no fue confirmado en Garage (status <> 'ready').",
			},
		},
		FallbackCode: ErrorCodeSpec{
			Code:         httputil.CodeInternalError,
			HTTPStatuses: []int{500, 503},
			Description:  "Error interno inesperado del servidor.",
		},
	}
}
