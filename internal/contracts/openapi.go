package contracts

import (
	"fmt"
	"strings"

	invdomain "github.com/odiseo0/magatzem-api/internal/inventory/domain"
	syncdomain "github.com/odiseo0/magatzem-api/internal/sync/domain"
)

const openAPIVersion = "3.1.0"

// BuildOpenAPIDocument builds the deterministic OpenAPI 3.1 specification covering all Phase 1 and Phase 2 routes.
// Source: https://spec.openapis.org/oas/v3.1.0.html
func BuildOpenAPIDocument() map[string]any {
	schemas := rewriteRefsToOpenAPI(BuildSchemasDefs()).(map[string]any)

	return map[string]any{
		"openapi":           openAPIVersion,
		"jsonSchemaDialect": jsonSchemaDraft202012,
		"info": map[string]any{
			"title":   "Magatzem API v1",
			"version": ContractVersion,
			"description": "Authoritative HTTP REST, transactional Kardex/FEFO, and offline-first sync API " +
				"serving magatzem clients over Go net/http and PostgreSQL.",
		},
		"components": map[string]any{
			"securitySchemes": map[string]any{
				"bearerAuth": map[string]any{
					"type":         "http",
					"scheme":       "bearer",
					"bearerFormat": "JWT or mgz_it_* integration_token",
				},
			},
			"parameters": buildOpenAPIParameters(),
			"responses":  buildOpenAPIErrorResponses(),
			"schemas":    schemas,
		},
		"paths": buildOpenAPIPaths(),
	}
}

func buildOpenAPIParameters() map[string]any {
	uuidSchema := map[string]any{"$ref": "#/components/schemas/UUIDv7"}
	return map[string]any{
		"WorkspaceIDHeader": map[string]any{
			"name":        "X-Workspace-Id",
			"in":          "header",
			"required":    true,
			"description": "Active workspace UUIDv7 identifier.",
			"schema":      uuidSchema,
		},
		"IdempotencyKeyHeader": map[string]any{
			"name":        "Idempotency-Key",
			"in":          "header",
			"required":    false,
			"description": "Optional client-generated UUIDv7 for idempotent REST retries.",
			"schema":      uuidSchema,
		},
		"PageQuery": map[string]any{
			"name":     "page",
			"in":       "query",
			"required": false,
			"schema":   intProp(1, 1_000_000),
		},
		"LimitQuery": map[string]any{
			"name":     "limit",
			"in":       "query",
			"required": false,
			"schema":   intProp(1, 200),
		},
		"UserIDPath":       pathUUIDParam("userId"),
		"TokenIDPath":      pathUUIDParam("tokenId"),
		"MediaIDPath":      pathUUIDParam("mediaId"),
		"LocationIDPath":   pathUUIDParam("locationId"),
		"SupplierIDPath":   pathUUIDParam("supplierId"),
		"ItemIDPath":       pathUUIDParam("itemId"),
		"BatchIDPath":      pathUUIDParam("batchId"),
		"IncidentIDPath":   pathUUIDParam("incidentId"),
		"CycleCountIDPath": pathUUIDParam("cycleCountId"),
		"OrderIDPath":      pathUUIDParam("orderId"),
		"TagIDPath":        pathUUIDParam("tagId"),
		"OperationIDPath":  pathUUIDParam("operationId"),
		"JobIDPath":        pathUUIDParam("jobId"),
		"TemplateIDPath":   pathUUIDParam("templateId"),
		"TemplateEntityPath": map[string]any{
			"name":     "entity",
			"in":       "path",
			"required": true,
			"schema":   map[string]any{"$ref": "#/components/schemas/ImportEntityKind"},
		},
		"ProfilePath": map[string]any{
			"name":     "profile",
			"in":       "path",
			"required": true,
			"schema":   map[string]any{"$ref": "#/components/schemas/StarterTemplateProfile"},
		},
		"EPCPath": map[string]any{
			"name":     "epc",
			"in":       "path",
			"required": true,
			"schema":   map[string]any{"type": "string", "minLength": 1, "maxLength": 128},
		},
	}
}

func buildOpenAPIErrorResponses() map[string]any {
	errContent := map[string]any{
		"application/json": map[string]any{
			"schema": map[string]any{"$ref": "#/components/schemas/ErrorEnvelope"},
		},
	}
	return map[string]any{
		"BadRequest":   map[string]any{"description": "Validation or malformed payload error.", "content": errContent},
		"Unauthorized": map[string]any{"description": "Missing, expired, or invalid bearer token.", "content": errContent},
		"Forbidden":    map[string]any{"description": "Insufficient workspace permission or scope.", "content": errContent},
		"NotFound":     map[string]any{"description": "Resource not found inside workspace.", "content": errContent},
		"Conflict":     map[string]any{"description": "Version, stock, expired/quarantined batch, EPC, or media conflict.", "content": errContent},
		"ServiceUnavailable": map[string]any{"description": "Database or upstream dependency unavailable.", "content": errContent},
		"InternalServerError": map[string]any{"description": "Unexpected internal server error.", "content": errContent},
		"Unprocessable": map[string]any{
			"description": "Domain rule or cycle-count positive adjustment batch requirement error.",
			"content":     errContent,
		},
	}
}

func buildOpenAPIPaths() map[string]any {
	return map[string]any{
		"/healthz": map[string]any{
			"get": map[string]any{
				"operationId": "getHealthz",
				"summary":     "Database liveness/readiness check",
				"tags":        []string{"system"},
				"responses": map[string]any{
					"200": jsonResp("Healthy", refSchema("HealthResponse")),
					"503": errRef("ServiceUnavailable"),
				},
			},
		},
		"/v1/auth/config": map[string]any{
			"get": map[string]any{
				"operationId": "getAuthConfig",
				"summary":     "Public Authentik OIDC PKCE configuration",
				"tags":        []string{"auth"},
				"responses": map[string]any{
					"200": jsonResp("OIDC public config", refSchema("AuthPublicConfig")),
					"500": errRef("InternalServerError"),
				},
			},
		},
		"/v1/auth/me": map[string]any{
			"get": map[string]any{
				"operationId": "getAuthMe",
				"summary":     "Authenticated user profile with JIT provisioning and workspaces",
				"tags":        []string{"auth"},
				"security":    bearerSecurity(),
				"responses": map[string]any{
					"200": jsonResp("User profile", refSchema("UserProfile")),
					"401": errRef("Unauthorized"),
					"403": errRef("Forbidden"),
					"404": errRef("NotFound"),
					"500": errRef("InternalServerError"),
				},
			},
		},
		"/v1/workspaces/current": map[string]any{
			"get": wsOp("getCurrentWorkspace", "Active workspace RBAC context", "workspaces", nil, nil, map[string]any{
				"200": jsonResp("Workspace context", refSchema("WorkspaceContext")),
			}),
		},
		"/v1/workspace/members": map[string]any{
			"get": wsOp("listWorkspaceMembers", "List workspace members (owner only)", "workspaces", nil, nil, map[string]any{
				"200": jsonResp("Workspace members", refSchema("MemberListResponse")),
			}),
		},
		"/v1/workspace/members/{userId}/permissions": map[string]any{
			"put": wsOp("updateMemberPermissions", "Update member permissions (owner only, online-only)", "workspaces",
				[]any{paramRef("UserIDPath")},
				reqBody("UpdateMemberPermissionsRequest"),
				map[string]any{
					"200": jsonResp("Updated member", refSchema("Member")),
					"404": errRef("NotFound"),
					"409": errRef("Conflict"),
				},
			),
		},
		"/v1/integration-tokens": map[string]any{
			"get": wsOp("listIntegrationTokens", "List integration tokens without secrets (owner only)", "workspaces", nil, nil, map[string]any{
				"200": jsonResp("Integration token list", refSchema("IntegrationTokenListResponse")),
			}),
			"post": wsOp("createIntegrationToken", "Create integration token returning secret once (owner only, online-only)", "workspaces",
				nil,
				reqBody("CreateIntegrationTokenRequest"),
				map[string]any{
					"201": jsonResp("Created integration token", refSchema("CreatedIntegrationToken")),
				},
			),
		},
		"/v1/integration-tokens/{tokenId}": map[string]any{
			"delete": wsOp("revokeIntegrationToken", "Revoke integration token immediately (owner only, online-only)", "workspaces",
				[]any{paramRef("TokenIDPath")},
				nil,
				map[string]any{
					"204": map[string]any{"description": "Token revoked"},
					"404": errRef("NotFound"),
				},
			),
		},
		"/v1/locations": map[string]any{
			"get": wsOp("listLocations", "List workspace locations or nested hierarchy tree", "locations",
				[]any{
					queryParam("parentId", false, map[string]any{"type": "string", "description": "UUIDv7 or 'root'"}),
					queryParam("locationType", false, refSchema("LocationType")),
					queryParam("locationRole", false, refSchema("LocationRole")),
					queryParam("status", false, refSchema("RecordStatus")),
					queryParam("view", false, strEnum("list", "tree")),
					paramRef("PageQuery"),
					paramRef("LimitQuery"),
				},
				nil,
				map[string]any{
					"200": jsonResp("Location list or hierarchy tree", map[string]any{
						"oneOf": []any{
							refSchema("LocationListResponse"),
							refSchema("LocationTreeResponse"),
						},
					}),
				},
			),
			"post": wsOp("createLocation", "Create warehouse location", "locations",
				nil,
				reqBody("CreateLocationRequest"),
				map[string]any{
					"201": jsonResp("Created location", refSchema("Location")),
					"409": errRef("Conflict"),
					"422": errRef("Unprocessable"),
				},
			),
		},
		"/v1/locations/lookup": map[string]any{
			"get": wsOp("lookupLocation", "Lookup active location by exactly one of qrToken or rfidEpc", "locations",
				[]any{
					queryParamWithDesc("qrToken", false, "Location QR token (mutually exclusive with rfidEpc; provide exactly one).", strProp(1, invdomain.MaxQRTokenBytes)),
					queryParamWithDesc("rfidEpc", false, "Location or RFID-bound EPC (mutually exclusive with qrToken; provide exactly one).", strProp(1, invdomain.MaxRFIDEPCBytes)),
				},
				nil,
				map[string]any{
					"200": jsonResp("Resolved location", refSchema("Location")),
					"404": errRef("NotFound"),
				},
			),
		},
		"/v1/locations/{locationId}": map[string]any{
			"patch": wsOp("updateLocation", "Update location with optimistic locking (expectedVersion)", "locations",
				[]any{paramRef("LocationIDPath")},
				reqBody("UpdateLocationRequest"),
				map[string]any{
					"200": jsonResp("Updated location", refSchema("Location")),
					"404": errRef("NotFound"),
					"409": errRef("Conflict"),
					"422": errRef("Unprocessable"),
				},
			),
		},
		"/v1/suppliers": map[string]any{
			"get": wsOp("listSuppliers", "List workspace suppliers", "suppliers",
				[]any{
					queryParam("status", false, refSchema("RecordStatus")),
					queryParam("q", false, strProp(1, invdomain.MaxNameBytes)),
					paramRef("PageQuery"),
					paramRef("LimitQuery"),
				},
				nil,
				map[string]any{
					"200": jsonResp("Supplier list", refSchema("SupplierListResponse")),
				},
			),
			"post": wsOp("createSupplier", "Create supplier", "suppliers",
				nil,
				reqBody("CreateSupplierRequest"),
				map[string]any{
					"201": jsonResp("Created supplier", refSchema("Supplier")),
					"422": errRef("Unprocessable"),
				},
			),
		},
		"/v1/suppliers/{supplierId}": map[string]any{
			"patch": wsOp("updateSupplier", "Update supplier with optimistic locking (expectedVersion)", "suppliers",
				[]any{paramRef("SupplierIDPath")},
				reqBody("UpdateSupplierRequest"),
				map[string]any{
					"200": jsonResp("Updated supplier", refSchema("Supplier")),
					"404": errRef("NotFound"),
					"409": errRef("Conflict"),
					"422": errRef("Unprocessable"),
				},
			),
		},
		"/v1/items": map[string]any{
			"get": wsOp("listItems", "Search and filter catalog items with stock totals and alert status", "items",
				[]any{
					queryParam("q", false, strProp(1, invdomain.MaxNameBytes)),
					queryParam("category", false, strProp(1, invdomain.MaxCategoryBytes)),
					queryParam("itemKind", false, refSchema("ItemKind")),
					queryParam("status", false, refSchema("RecordStatus")),
					queryParam("locationId", false, refSchema("UUIDv7")),
					queryParam("alertStatus", false, refSchema("ItemAlertStatus")),
					paramRef("PageQuery"),
					paramRef("LimitQuery"),
				},
				nil,
				map[string]any{
					"200": jsonResp("Catalog item summary list", refSchema("ItemListResponse")),
				},
			),
			"post": wsOp("createItem", "Create catalog item and Multi-UOM conversions", "items",
				nil,
				reqBody("CreateItemRequest"),
				map[string]any{
					"201": jsonResp("Created item with UOMs", refSchema("ItemWithUOMs")),
					"409": errRef("Conflict"),
					"422": errRef("Unprocessable"),
				},
			),
		},
		"/v1/items/lookup": map[string]any{
			"get": wsOp("lookupItem", "Resolve active item by exactly one of barcode (including item_uoms) or qrToken", "items",
				[]any{
					queryParamWithDesc("barcode", false, "Item or UOM barcode (mutually exclusive with qrToken; provide exactly one).", strProp(1, invdomain.MaxBarcodeBytes)),
					queryParamWithDesc("qrToken", false, "Item QR token (mutually exclusive with barcode; provide exactly one).", strProp(1, invdomain.MaxQRTokenBytes)),
				},
				nil,
				map[string]any{
					"200": jsonResp("Lookup result with factorToBase", refSchema("ItemLookupResult")),
					"404": errRef("NotFound"),
				},
			),
		},
		"/v1/items/{itemId}": map[string]any{
			"get": wsOp("getItemDetail", "Get full item detail with balances, UOMs, batches, and RFID tags", "items",
				[]any{paramRef("ItemIDPath")},
				nil,
				map[string]any{
					"200": jsonResp("Item detail", refSchema("ItemDetail")),
					"404": errRef("NotFound"),
				},
			),
			"patch": wsOp("updateItem", "Update item and optionally reconcile UOMs (expectedVersion)", "items",
				[]any{paramRef("ItemIDPath")},
				reqBody("UpdateItemRequest"),
				map[string]any{
					"200": jsonResp("Updated item with UOMs", refSchema("ItemWithUOMs")),
					"404": errRef("NotFound"),
					"409": errRef("Conflict"),
					"422": errRef("Unprocessable"),
				},
			),
		},
		"/v1/movements": map[string]any{
			"post": wsOp("recordMovement", "Record immutable Kardex movement with deterministic FOR UPDATE and automatic FEFO", "kardex",
				[]any{paramRef("IdempotencyKeyHeader")},
				reqBody("RecordMovementRequest"),
				map[string]any{
					"201": jsonResp("Movement recorded", refSchema("RecordMovementResult")),
					"200": jsonRespWithHeaders("Idempotent replay of prior operationId", refSchema("RecordMovementResult"), map[string]any{
						"Idempotent-Replayed": map[string]any{
							"description": "Always 'true' when returning an idempotently replayed movement result.",
							"required":    true,
							"schema": map[string]any{
								"type": "string",
								"enum": []string{"true"},
							},
						},
					}),
					"404": errRef("NotFound"),
					"409": errRef("Conflict"),
					"422": errRef("Unprocessable"),
				},
			),
		},
		"/v1/items/{itemId}/movements": map[string]any{
			"get": wsOp("listItemMovements", "List paginated Kardex history for item", "kardex",
				[]any{
					paramRef("ItemIDPath"),
					queryParam("locationId", false, refSchema("UUIDv7")),
					queryParam("batchId", false, refSchema("UUIDv7")),
					queryParam("movementKind", false, refSchema("MovementKind")),
					paramRef("PageQuery"),
					paramRef("LimitQuery"),
				},
				nil,
				map[string]any{
					"200": jsonResp("Movement list", refSchema("MovementListResponse")),
					"404": errRef("NotFound"),
				},
			),
		},
		"/v1/items/{itemId}/batches": map[string]any{
			"get": wsOp("listItemBatches", "List FEFO-ordered batches for item with computed expiryBand", "kardex",
				[]any{
					paramRef("ItemIDPath"),
					queryParam("locationId", false, refSchema("UUIDv7")),
					queryParam("status", false, refSchema("BatchStatus")),
					paramRef("PageQuery"),
					paramRef("LimitQuery"),
				},
				nil,
				map[string]any{
					"200": jsonResp("Batch list", refSchema("BatchListResponse")),
					"404": errRef("NotFound"),
				},
			),
		},
		"/v1/batches/{batchId}/quarantine": map[string]any{
			"post": wsOp("quarantineBatch", "Quarantine batch with mandatory reason and expectedVersion", "batches",
				[]any{paramRef("BatchIDPath")},
				reqBody("QuarantineBatchRequest"),
				map[string]any{
					"200": jsonResp("Quarantined batch", refSchema("Batch")),
					"404": errRef("NotFound"),
					"409": errRef("Conflict"),
					"422": errRef("Unprocessable"),
				},
			),
		},
		"/v1/batches/{batchId}/release": map[string]any{
			"post": wsOp("releaseBatch", "Release non-expired quarantined batch back to active status", "batches",
				[]any{paramRef("BatchIDPath")},
				reqBody("ReleaseBatchRequest"),
				map[string]any{
					"200": jsonResp("Released batch", refSchema("Batch")),
					"404": errRef("NotFound"),
					"409": errRef("Conflict"),
					"422": errRef("Unprocessable"),
				},
			),
		},
		"/v1/sync/snapshot": map[string]any{
			"get": wsOp("getSyncSnapshot", "Download REPEATABLE READ workspace state and cursor", "sync",
				nil,
				nil,
				map[string]any{
					"200": jsonResp("Consistent sync snapshot", refSchema("SyncSnapshot")),
				},
			),
		},
		"/v1/sync/changes": map[string]any{
			"get": wsOp("listSyncChanges", "Download incremental sync deltas after cursor", "sync",
				[]any{
					queryParam("cursor", false, int64Prop(0)),
					queryParam("limit", false, intProp(1, syncdomain.MaxChangesLimit)),
					queryParam("audience", false, refSchema("SyncAudience")),
				},
				nil,
				map[string]any{
					"200": jsonResp("Incremental change page", refSchema("SyncChangesResult")),
				},
			),
		},
		"/v1/sync/operations": map[string]any{
			"post": wsOp("processSyncOperations", "Process ordered offline operation batch with per-operation idempotent receipts", "sync",
				nil,
				reqBody("SyncOperationsRequest"),
				map[string]any{
					"200": jsonResp("Ordered per-operation receipts", refSchema("SyncOperationsResult")),
				},
			),
		},
		"/v1/sync/stream": map[string]any{
			"get": wsOp("streamSyncEvents", "Subscribe to real-time SSE workspace sync notifications", "sync",
				[]any{
					queryParam("cursor", false, int64Prop(0)),
					map[string]any{
						"name":        "Last-Event-ID",
						"in":          "header",
						"required":    false,
						"description": "Last seen SSE cursor sequence for reconnect catch-up.",
						"schema":      map[string]any{"type": "string", "pattern": "^(0|[1-9][0-9]*)$"},
					},
				},
				nil,
				map[string]any{
					"200": map[string]any{
						"description": "Server-Sent Events notification stream",
						"content": map[string]any{
							"text/event-stream": map[string]any{
								"schema": map[string]any{"type": "string"},
							},
						},
					},
				},
			),
		},
		"/v1/sync/conflicts/{operationId}/resolve": map[string]any{
			"post": wsOp("resolveSyncConflict", "Resolve escalated offline sync conflict or rejected receipt (human-only)", "sync",
				[]any{paramRef("OperationIDPath")},
				reqBody("ResolveSyncConflictRequest"),
				map[string]any{
					"200": jsonRespWithHeaders("Conflict resolved", refSchema("ResolveSyncConflictResult"), map[string]any{
						"Idempotent-Replayed": map[string]any{
							"description": "Present ('true') when returning an idempotently replayed conflict resolution.",
							"schema":      map[string]any{"type": "string", "enum": []string{"true"}},
						},
					}),
					"404": errRef("NotFound"),
					"409": errRef("Conflict"),
					"422": errRef("Unprocessable"),
				},
			),
		},
		"/v1/media/presign-upload": map[string]any{
			"post": wsOp("presignMediaUpload", "Create pending media record and return presigned Garage S3 PUT URL (human-only)", "media",
				nil,
				reqBody("PresignUploadRequest"),
				map[string]any{
					"201": jsonResp("Presigned PUT upload grant", refSchema("PresignUploadResponse")),
					"422": errRef("Unprocessable"),
					"503": errRef("ServiceUnavailable"),
				},
			),
		},
		"/v1/media/{mediaId}/confirm": map[string]any{
			"post": wsOp("confirmMediaUpload", "Verify uploaded object via Garage HeadObject outside DB TX and mark ready (human-only)", "media",
				[]any{paramRef("MediaIDPath")},
				nil,
				map[string]any{
					"200": jsonResp("Confirmed ready media asset", refSchema("MediaAsset")),
					"404": errRef("NotFound"),
					"409": errRef("Conflict"),
					"503": errRef("ServiceUnavailable"),
				},
			),
		},
		"/v1/media/{mediaId}/presign-download": map[string]any{
			"get": wsOp("presignMediaDownload", "Return presigned Garage S3 GET URL for a ready media asset", "media",
				[]any{paramRef("MediaIDPath")},
				nil,
				map[string]any{
					"200": jsonResp("Presigned GET download grant", refSchema("PresignDownloadResponse")),
					"404": errRef("NotFound"),
					"409": errRef("Conflict"),
					"503": errRef("ServiceUnavailable"),
				},
			),
		},
		"/v1/alerts/summary": map[string]any{
			"get": wsOp("getAlertsSummary", "Aggregate dashboard counts for out-of-stock, low-stock, expiry, incidents, and pending sync reviews", "alerts",
				nil,
				nil,
				map[string]any{
					"200": jsonResp("Workspace alerts summary", refSchema("AlertsSummary")),
				},
			),
		},
		"/v1/templates/{profile}/apply": map[string]any{
			"post": wsOp("applyStarterTemplate", "Idempotently seed starter warehouse locations, items, and UOMs by template profile", "templates",
				[]any{paramRef("ProfilePath")},
				nil,
				map[string]any{
					"200": jsonResp("Starter template application result", refSchema("ApplyTemplateResponse")),
					"422": errRef("Unprocessable"),
				},
			),
		},
		"/v1/incidents": map[string]any{
			"get": wsOp("listIncidents", "List workspace incidents with optional status and incidentType filters", "incidents",
				[]any{
					queryParam("status", false, refSchema("IncidentStatus")),
					queryParam("incidentType", false, refSchema("IncidentType")),
					paramRef("PageQuery"),
					paramRef("LimitQuery"),
				},
				nil,
				map[string]any{
					"200": jsonResp("Incident list", refSchema("IncidentListResponse")),
				},
			),
			"post": wsOp("createIncident", "Report a floor, dock, or blind-receiving incident", "incidents",
				nil,
				reqBody("CreateIncidentRequest"),
				map[string]any{
					"201": jsonResp("Created open incident", refSchema("Incident")),
					"409": errRef("Conflict"),
					"422": errRef("Unprocessable"),
				},
			),
		},
		"/v1/incidents/{incidentId}/resolve": map[string]any{
			"patch": wsOp("resolveIncident", "Resolve or dismiss an open incident", "incidents",
				[]any{paramRef("IncidentIDPath")},
				reqBody("ResolveIncidentRequest"),
				map[string]any{
					"200": jsonResp("Resolved incident", refSchema("Incident")),
					"404": errRef("NotFound"),
					"422": errRef("Unprocessable"),
				},
			),
		},
		"/v1/cycle-counts": map[string]any{
			"post": wsOp("startCycleCount", "Open a cycle count session scoped globally, by location, or by ABC class (human-only)", "cycle-counts",
				nil,
				reqBody("StartCycleCountRequest"),
				map[string]any{
					"201": jsonResp("Opened cycle count session", refSchema("CycleCount")),
					"404": errRef("NotFound"),
					"409": errRef("Conflict"),
					"422": errRef("Unprocessable"),
				},
			),
		},
		"/v1/cycle-counts/{cycleCountId}/submit": map[string]any{
			"post": wsOp("submitCycleCount", "Submit physical counts and generate Kardex cycle_count_adjustment movements (human-only)", "cycle-counts",
				[]any{paramRef("CycleCountIDPath"), paramRef("IdempotencyKeyHeader")},
				reqBody("SubmitCycleCountRequest"),
				map[string]any{
					"200": jsonRespWithHeaders("Completed cycle count with lines and movements", refSchema("CycleCountWithLines"), map[string]any{
						"Idempotent-Replayed": map[string]any{
							"description": "Present ('true') when returning a deduplicated replay of the same operationId.",
							"schema":      map[string]any{"type": "string", "enum": []string{"true"}},
						},
					}),
					"404": errRef("NotFound"),
					"409": errRef("Conflict"),
					"422": errRef("Unprocessable"),
				},
			),
		},
		"/v1/restock/suggestions": map[string]any{
			"get": wsOp("getRestockSuggestions", "Compute replenishment suggestions grouped by preferred supplier", "restock",
				nil,
				nil,
				map[string]any{
					"200": jsonResp("Grouped restock suggestions", refSchema("RestockSuggestionsResponse")),
				},
			),
		},
		"/v1/restock-orders": map[string]any{
			"get": wsOp("listRestockOrders", "List supplier restock orders and lines", "restock",
				[]any{
					queryParam("status", false, refSchema("RestockOrderStatus")),
					queryParam("supplierId", false, refSchema("UUIDv7")),
					paramRef("PageQuery"),
					paramRef("LimitQuery"),
				},
				nil,
				map[string]any{
					"200": jsonResp("Restock order list", refSchema("RestockOrderListResponse")),
				},
			),
			"post": wsOp("createRestockOrder", "Create a draft supplier restock order (human-only)", "restock",
				nil,
				reqBody("CreateRestockOrderRequest"),
				map[string]any{
					"201": jsonResp("Created restock order with lines", refSchema("RestockOrderWithItems")),
					"409": errRef("Conflict"),
					"422": errRef("Unprocessable"),
				},
			),
		},
		"/v1/restock-orders/{orderId}": map[string]any{
			"put": wsOp("updateRestockOrder", "Update a draft/sent restock order with expectedVersion locking (human-only)", "restock",
				[]any{paramRef("OrderIDPath")},
				reqBody("UpdateRestockOrderRequest"),
				map[string]any{
					"200": jsonResp("Updated restock order with lines", refSchema("RestockOrderWithItems")),
					"404": errRef("NotFound"),
					"409": errRef("Conflict"),
					"422": errRef("Unprocessable"),
				},
			),
		},
		"/v1/restock-orders/{orderId}/send": map[string]any{
			"post": wsOp("sendRestockOrder", "Mark draft restock order as sent and stamp orderedAt (human-only)", "restock",
				[]any{paramRef("OrderIDPath")},
				optReqBody("SendRestockOrderRequest"),
				map[string]any{
					"200": jsonResp("Sent restock order", refSchema("RestockOrderWithItems")),
					"404": errRef("NotFound"),
					"409": errRef("Conflict"),
					"422": errRef("Unprocessable"),
				},
			),
		},
		"/v1/restock-orders/{orderId}/receive": map[string]any{
			"post": wsOp("receiveRestockOrder", "Record physical/blind receiving, update Kardex/batches, and open discrepancy incidents (human-only)", "restock",
				[]any{paramRef("OrderIDPath"), paramRef("IdempotencyKeyHeader")},
				reqBody("ReceiveRestockOrderRequest"),
				map[string]any{
					"200": jsonRespWithHeaders("Received order with generated movements and discrepancy incidents", refSchema("ReceiveRestockOrderResult"), map[string]any{
						"Idempotent-Replayed": map[string]any{
							"description": "Present ('true') when returning a deduplicated replay of the same operationId.",
							"schema":      map[string]any{"type": "string", "enum": []string{"true"}},
						},
					}),
					"404": errRef("NotFound"),
					"409": errRef("Conflict"),
					"422": errRef("Unprocessable"),
				},
			),
		},
		"/v1/rfid/tags": map[string]any{
			"post": wsOp("createRfidTag", "Register a physical UHF/NFC RFID tag bound to a unit, pack, batch, asset, or location", "rfid",
				nil,
				reqBody("CreateRFIDTagRequest"),
				map[string]any{
					"201": jsonResp("Registered RFID tag", refSchema("RFIDTag")),
					"409": errRef("Conflict"),
					"422": errRef("Unprocessable"),
				},
			),
		},
		"/v1/rfid/tags/{epc}": map[string]any{
			"get": wsOp("lookupRfidTagByEpc", "Lookup RFID tag binding by EPC (supports inventory_read or rfid:ingest)", "rfid",
				[]any{paramRef("EPCPath")},
				nil,
				map[string]any{
					"200": jsonResp("RFID tag binding", refSchema("RFIDTag")),
					"404": errRef("NotFound"),
				},
			),
		},
		"/v1/rfid/tags/{tagId}": map[string]any{
			"patch": wsOp("updateRfidTag", "Update RFID tag status or target binding with expectedVersion optimistic locking", "rfid",
				[]any{paramRef("TagIDPath")},
				reqBody("UpdateRFIDTagRequest"),
				map[string]any{
					"200": jsonResp("Updated RFID tag", refSchema("RFIDTag")),
					"404": errRef("NotFound"),
					"409": errRef("Conflict"),
					"422": errRef("Unprocessable"),
				},
			),
		},
		"/v1/rfid/scan-sessions": map[string]any{
			"post": wsOp("ingestRfidScanSession", "Ingest deduplicated RFID UHF/NFC burst reads and generate Kardex movements (requires operationId or Idempotency-Key; supports rfid:ingest)", "rfid",
				[]any{paramRef("IdempotencyKeyHeader")},
				reqBody("IngestScanSessionRequest"),
				map[string]any{
					"200": jsonRespWithHeaders("Processed or partially failed RFID burst session", refSchema("ScanSessionResult"), map[string]any{
						"Idempotent-Replayed": map[string]any{
							"description": "Present ('true') when returning a deduplicated replay of the same operationId.",
							"schema":      map[string]any{"type": "string", "enum": []string{"true"}},
						},
					}),
					"404": errRef("NotFound"),
					"409": errRef("Conflict"),
					"422": errRef("Unprocessable"),
				},
			),
		},
		"/v1/analytics/weekly-kpis": map[string]any{
			"get": wsOp("getWeeklyKPIs", "Compute Monday executive KPIs (DOH, Category A stockout %, dead stock, GMROI, cost coverage) (analytics_read)", "analytics",
				nil,
				nil,
				map[string]any{
					"200": jsonResp("Weekly executive KPIs", refSchema("WeeklyKPIs")),
				},
			),
		},
		"/v1/analytics/abc": map[string]any{
			"get": wsOp("getABCClassification", "Compute Pareto 80/15/5 SKU ABC classification over 90d or 180d (analytics_read)", "analytics",
				[]any{
					queryParam("windowDays", false, map[string]any{"type": "integer", "enum": []int{90, 180}}),
				},
				nil,
				map[string]any{
					"200": jsonResp("Pareto ABC classification result", refSchema("ABCClassificationResult")),
				},
			),
		},
		"/v1/analytics/replenishment-recommendations": map[string]any{
			"get": wsOp("getReplenishmentRecommendations", "Compute ROP and EOQ replenishment recommendations for active SKUs (analytics_read)", "analytics",
				nil,
				nil,
				map[string]any{
					"200": jsonResp("ROP/EOQ recommendations", refSchema("ReplenishmentRecommendationsResponse")),
				},
			),
		},
		"/v1/imports/templates/{entity}/xlsx": map[string]any{
			"get": wsOp("downloadImportTemplate", "Download smart .xlsx import template with Text (@) ID columns and dropdown validations (human inventory_manage)", "imports",
				[]any{paramRef("TemplateEntityPath")},
				nil,
				map[string]any{
					"200": binaryResp("Smart Excel import template (.xlsx)", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"),
				},
			),
		},
		"/v1/restock-orders/{orderId}/pdf": map[string]any{
			"get": wsOp("getRestockOrderPDF", "Render synchronous supplier restock order PDF via Gotenberg v8 (human inventory_read)", "exports",
				[]any{paramRef("OrderIDPath")},
				nil,
				map[string]any{
					"200": binaryResp("Restock order PDF", "application/pdf"),
					"404": errRef("NotFound"),
					"503": errRef("ServiceUnavailable"),
				},
			),
		},
		"/v1/cycle-counts/{cycleCountId}/pdf": map[string]any{
			"get": wsOp("getCycleCountPDF", "Render synchronous cycle count report PDF via Gotenberg v8 (human inventory_read)", "exports",
				[]any{paramRef("CycleCountIDPath")},
				nil,
				map[string]any{
					"200": binaryResp("Cycle count PDF", "application/pdf"),
					"404": errRef("NotFound"),
					"503": errRef("ServiceUnavailable"),
				},
			),
		},
		"/v1/analytics/weekly-kpis/pdf": map[string]any{
			"get": wsOp("getWeeklyKPIsPDF", "Render synchronous Monday executive weekly KPI summary PDF via Gotenberg v8 (human analytics_read)", "exports",
				nil,
				nil,
				map[string]any{
					"200": binaryResp("Weekly KPIs PDF", "application/pdf"),
					"503": errRef("ServiceUnavailable"),
				},
			),
		},
		"/v1/exports/labels/pdf": map[string]any{
			"post": wsOp("renderLabelsPDF", "Render synchronous QR and Code128 label sheet PDF via Gotenberg v8 (human inventory_read)", "exports",
				nil,
				reqBody("RenderLabelsPDFRequest"),
				map[string]any{
					"200": binaryResp("QR/Code128 label sheets PDF", "application/pdf"),
					"503": errRef("ServiceUnavailable"),
				},
			),
		},
		"/v1/exports": map[string]any{
			"post": wsOp("createExportJob", "Enqueue asynchronous Excel/CSV/PDF report export job (human inventory_read or analytics_read)", "exports",
				nil,
				reqBody("CreateExportRequest"),
				map[string]any{
					"202": jsonResp("Queued export job", refSchema("ExportJob")),
					"503": errRef("ServiceUnavailable"),
				},
			),
		},
		"/v1/exports/{jobId}": map[string]any{
			"get": wsOp("getExportJob", "Inspect async export job status and metadata (human inventory_read or analytics_read)", "exports",
				[]any{paramRef("JobIDPath")},
				nil,
				map[string]any{
					"200": jsonResp("Export job status", refSchema("ExportJob")),
					"404": errRef("NotFound"),
				},
			),
		},
		"/v1/exports/{jobId}/download": map[string]any{
			"get": wsOp("downloadExportJob", "Issue presigned Garage S3 download URL for a completed export_report artifact", "exports",
				[]any{paramRef("JobIDPath")},
				nil,
				map[string]any{
					"200": jsonResp("Presigned export download URL", refSchema("PresignDownloadResponse")),
					"404": errRef("NotFound"),
					"409": errRef("Conflict"),
					"503": errRef("ServiceUnavailable"),
				},
			),
		},
		"/v1/imports": map[string]any{
			"post": wsOp("createImportJob", "Inspect uploaded import_file magic bytes/encoding/delimiter/date1904 and create staged import job (human inventory_manage)", "imports",
				nil,
				reqBody("CreateImportJobRequest"),
				map[string]any{
					"201": jsonResp("Previewed import job", refSchema("ImportJob")),
					"404": errRef("NotFound"),
					"409": errRef("Conflict"),
					"503": errRef("ServiceUnavailable"),
				},
			),
		},
		"/v1/imports/{jobId}": map[string]any{
			"get": wsOp("getImportJob", "Fetch import job status and up to 100 sample staged error rows (human inventory_manage)", "imports",
				[]any{paramRef("JobIDPath")},
				nil,
				map[string]any{
					"200": jsonResp("Import job detail", refSchema("ImportJobDetail")),
					"404": errRef("NotFound"),
				},
			),
		},
		"/v1/imports/{jobId}/validate": map[string]any{
			"post": wsOp("validateImportJob", "Run streaming dry-run validation against PostgreSQL batch lookups and generate error_report.xlsx (human inventory_manage)", "imports",
				[]any{paramRef("JobIDPath")},
				reqBody("ValidateImportJobRequest"),
				map[string]any{
					"200": jsonResp("Validated import job detail", refSchema("ImportJobDetail")),
					"404": errRef("NotFound"),
					"409": errRef("Conflict"),
					"503": errRef("ServiceUnavailable"),
				},
			),
		},
		"/v1/imports/{jobId}/commit": map[string]any{
			"post": wsOp("commitImportJob", "Enqueue idempotent transactional commit for a validated import job (human inventory_manage)", "imports",
				[]any{paramRef("JobIDPath")},
				nil,
				map[string]any{
					"202": jsonResp("Committing or completed import job", refSchema("ImportJob")),
					"404": errRef("NotFound"),
					"409": errRef("Conflict"),
				},
			),
		},
		"/v1/imports/{jobId}/error-report": map[string]any{
			"get": wsOp("downloadImportErrorReport", "Issue presigned Garage S3 download URL for job error_report.xlsx (human inventory_manage)", "imports",
				[]any{paramRef("JobIDPath")},
				nil,
				map[string]any{
					"200": jsonResp("Presigned error_report.xlsx download URL", refSchema("PresignDownloadResponse")),
					"404": errRef("NotFound"),
					"503": errRef("ServiceUnavailable"),
				},
			),
		},
		"/v1/imports/mapping-templates": map[string]any{
			"get": wsOp("listImportMappingTemplates", "List reusable column mapping templates for the workspace (human inventory_manage)", "imports",
				[]any{queryParam("entityKind", false, refSchema("ImportEntityKind"))},
				nil,
				map[string]any{
					"200": jsonResp("Saved mapping templates", refSchema("MappingTemplateListResponse")),
				},
			),
			"post": wsOp("createImportMappingTemplate", "Save reusable import column mapping template (human inventory_manage)", "imports",
				nil,
				reqBody("CreateMappingTemplateRequest"),
				map[string]any{
					"201": jsonResp("Created mapping template", refSchema("ImportMappingTemplate")),
					"409": errRef("Conflict"),
				},
			),
		},
		"/v1/imports/mapping-templates/{templateId}": map[string]any{
			"delete": wsOp("deleteImportMappingTemplate", "Delete an import mapping template from the workspace (human inventory_manage)", "imports",
				[]any{paramRef("TemplateIDPath")},
				nil,
				map[string]any{
					"204": map[string]any{"description": "Mapping template deleted"},
					"404": errRef("NotFound"),
				},
			),
		},
	}
}

func wsOp(id, summary, tag string, extraParams []any, body map[string]any, responses map[string]any) map[string]any {
	params := []any{paramRef("WorkspaceIDHeader")}
	params = append(params, extraParams...)

	allResps := map[string]any{
		"400": errRef("BadRequest"),
		"401": errRef("Unauthorized"),
		"403": errRef("Forbidden"),
		"500": errRef("InternalServerError"),
	}
	for k, v := range responses {
		allResps[k] = v
	}

	op := map[string]any{
		"operationId": id,
		"summary":     summary,
		"tags":        []string{tag},
		"security":    bearerSecurity(),
		"parameters":  params,
		"responses":   allResps,
	}
	if body != nil {
		op["requestBody"] = body
	}
	return op
}

func bearerSecurity() []any {
	return []any{map[string]any{"bearerAuth": []string{}}}
}

func paramRef(name string) map[string]any {
	return map[string]any{"$ref": "#/components/parameters/" + name}
}

func pathUUIDParam(name string) map[string]any {
	return map[string]any{
		"name":     name,
		"in":       "path",
		"required": true,
		"schema":   map[string]any{"$ref": "#/components/schemas/UUIDv7"},
	}
}

func queryParam(name string, required bool, schema map[string]any) map[string]any {
	return map[string]any{
		"name":     name,
		"in":       "query",
		"required": required,
		"schema":   rewriteRefsToOpenAPI(schema),
	}
}

func queryParamWithDesc(name string, required bool, description string, schema map[string]any) map[string]any {
	p := queryParam(name, required, schema)
	if description != "" {
		p["description"] = description
	}
	return p
}

func reqBody(schemaName string) map[string]any {
	return map[string]any{
		"required": true,
		"content": map[string]any{
			"application/json": map[string]any{
				"schema": refSchema(schemaName),
			},
		},
	}
}

func optReqBody(schemaName string) map[string]any {
	return map[string]any{
		"required": false,
		"content": map[string]any{
			"application/json": map[string]any{
				"schema": refSchema(schemaName),
			},
		},
	}
}

func jsonResp(description string, schema map[string]any) map[string]any {
	return map[string]any{
		"description": description,
		"content": map[string]any{
			"application/json": map[string]any{
				"schema": schema,
			},
		},
	}
}

func binaryResp(description, mediaType string) map[string]any {
	return map[string]any{
		"description": description,
		"content": map[string]any{
			mediaType: map[string]any{
				"schema": map[string]any{
					"type":   "string",
					"format": "binary",
				},
			},
		},
	}
}

func jsonRespWithHeaders(description string, schema map[string]any, headers map[string]any) map[string]any {
	resp := jsonResp(description, schema)
	if len(headers) > 0 {
		resp["headers"] = headers
	}
	return resp
}

func refSchema(name string) map[string]any {
	return map[string]any{"$ref": "#/components/schemas/" + name}
}

func errRef(name string) map[string]any {
	return map[string]any{"$ref": "#/components/responses/" + name}
}

// rewriteRefsToOpenAPI clones schema structures and maps JSON Schema $defs references
// to OpenAPI components/schemas references so both documents share a single source of truth.
func rewriteRefsToOpenAPI(v any) any {
	switch val := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, elem := range val {
			if k == "$ref" {
				if s, ok := elem.(string); ok {
					out[k] = strings.Replace(s, "#/$defs/", "#/components/schemas/", 1)
					continue
				}
			}
			out[k] = rewriteRefsToOpenAPI(elem)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, elem := range val {
			out[i] = rewriteRefsToOpenAPI(elem)
		}
		return out
	default:
		if s, ok := v.(string); ok && strings.HasPrefix(s, "#/$defs/") {
			return fmt.Sprintf("#/components/schemas/%s", strings.TrimPrefix(s, "#/$defs/"))
		}
		return v
	}
}
