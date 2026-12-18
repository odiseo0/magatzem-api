# Task List: P-20261218-01-api-phase2-operations

**Plan:** [plan.md](plan.md)
**Updated:** 2026-12-18

> Nota de entorno local (Windows PowerShell 5.1): si `go` no está en `PATH`, anteponer `$env:PATH = "C:\Program Files\Go\bin;$env:PATH"` antes de ejecutar comandos `go`.

---

## T01: Exponer `clientId` público en `GET /v1/auth/config` para flujo OIDC PKCE

**Status:** Done

**Description:** Añadir `AUTHENTIK_CLIENT_ID` en `internal/platform/config` (con fallback seguro a `AUTHENTIK_AUDIENCE` cuando no se defina por separado) y el campo `clientId` en `authdomain.AuthPublicConfig` (`GET /v1/auth/config`), cableándolo en `cmd/api/main.go` y documentándolo en `docs/api-v1.md` §2.1 para que el cliente nativo `magatzem` pueda iniciar OAuth2 Authorization Code + PKCE sin hardcodear identificadores de cliente. Mantiene `cmd/export-contracts --check` en verde sin tocar `contracts/api-v1/`, cuya regeneración completa con `clientId` y rutas de Fase 2 ocurre en `T17`. Habilita el flujo PKCE de `magatzem` sin dependencias previas.

**Acceptance criteria:**
- [x] `GET /v1/auth/config` devuelve `provider`, `issuerUrl`, `audience` y `clientId` (nunca vacío) sin requerir autenticación previa.
- [x] `config.Load()` acepta `AUTHENTIK_CLIENT_ID` opcional y usa `AUTHENTIK_AUDIENCE` como respaldo manteniendo el resto de validaciones existentes.
- [x] Las pruebas de `auth` y `config` verifican la serialización `clientId` en `GET /v1/auth/config` y `docs/api-v1.md` §2.1 queda sincronizado.

**Verification:**
- [x] Focused tests: `go test -count=1 -v ./internal/platform/config/... ./internal/auth/...`
- [x] Build or broader check: `go vet ./...; go build ./cmd/api`
- [x] Manual check: consultar `GET /v1/auth/config` contra handler de prueba comprobando que `clientId` coincide con la configuración.

**Dependencies:** None

**Files likely touched:**
- `internal/platform/config/config.go`
- `internal/auth/domain/auth.go`
- `internal/auth/application/service_test.go`
- `cmd/api/main.go`
- `docs/api-v1.md`

**Estimated scope:** S

---

## T02: Configurar entorno Garage S3 e implementar cliente `internal/platform/storage` (`aws-sdk-go-v2`)

**Status:** Done

**Description:** Añadir `github.com/aws/aws-sdk-go-v2` (`config`, `credentials`, `service/s3`) al módulo Go, extender `internal/platform/config` con la configuración tipada de Garage (`GARAGE_ENDPOINT`, `GARAGE_REGION`, `GARAGE_BUCKET`, `GARAGE_ACCESS_KEY_ID`, `GARAGE_SECRET_ACCESS_KEY`, `GARAGE_USE_PATH_STYLE`, TTLs de presign) con redacción de secretos en `LogValue()`/`String()`, e implementar `internal/platform/storage` tras la interfaz `ObjectStore` (`PresignPutObject`, `PresignGetObject`, `HeadObject`). Habilita `internal/media` sin acoplar reglas de dominio al SDK de AWS.

**Acceptance criteria:**
- [x] `config.Load()` carga y redacta credenciales de Garage S3 sin imprimir secretos en `slog`, errores ni `String()`.
- [x] `storage.GarageClient` configura `UsePathStyle`, `BaseEndpoint` y `s3.NewPresignClient` generando URLs prefirmadas PUT/GET compatibles con Garage (sin parámetros de checksum incompatibles) y ejecuta `HeadObject`.
- [x] Pruebas unitarias e integración contra servidor HTTP S3 mock verifican firma de URL PUT/GET, extracción de `ContentLength`/`ContentType` en `HeadObject` y mapeo de `404` a `ErrObjectNotFound`.

**Verification:**
- [x] Focused tests: `go test -count=1 -v ./internal/platform/config/... ./internal/platform/storage/...`
- [x] Build or broader check: `go vet ./...; go build ./...`
- [x] Manual check: inspeccionar la URL generada por `PresignPutObject` contra mock confirmando path-style (`/<bucket>/<key>`) y ausencia de credenciales en logs.

**Dependencies:** None

**Files likely touched:**
- `go.mod`
- `go.sum`
- `.env.example`
- `internal/platform/config/config.go`
- `internal/platform/storage/garage.go`

**Estimated scope:** M

---

## T03: Implementar dominio puro y repositorio PostgreSQL de `internal/media`

**Status:** Done

**Description:** Implementar `internal/media/domain` (cero imports de `net/http`, `pgx` o `aws-sdk-go-v2`: enums `Purpose`, `Status`, nomenclatura determinista `workspaces/{workspace_id}/{purpose}/{yyyy}/{mm}/{media_id}.{ext}`, validación de `mimeType`, `byteSize > 0` con tope máximo, hash `sha256` hex de 64 caracteres y errores sentinela `ErrMediaNotConfirmed`, `ErrMediaNotFound`, `ErrMediaValidation`) e implementar `internal/media/repository` sobre `db.DBTX` para insertar `media_assets` en `pending_upload`, bloquear con `SELECT ... FOR UPDATE`, marcar `ready` y verificar disponibilidad (`IsReadyTx`). Habilita los endpoints HTTP de medios y la validación `photoMediaId` en artículos e incidencias.

**Acceptance criteria:**
- [x] `internal/media/domain` compila con cero imports de `net/http`, `pgx` o `aws-sdk-go-v2` y deriva extensiones y claves de objeto seguras sin *path traversal*.
- [x] `internal/media/repository` acepta `db.DBTX` (sin `Commit`/`Rollback`), aísla todas las consultas por `workspace_id` y soporta `mediaId` UUIDv7 pregenerado por el cliente.
- [x] Pruebas unitarias de dominio y pruebas de repositorio contra `DATABASE_URL` cubren `pending_upload -> ready`, rechazo de tamaño/SHA inválido y aislamiento entre workspaces.

**Verification:**
- [x] Focused tests: `go test -count=1 -v ./internal/media/domain/... ./internal/media/repository/...`
- [x] Build or broader check: `go vet ./...; go build ./...`
- [x] Manual check: confirmar en `magatzem.media_assets` la clave `workspaces/<ws>/<purpose>/<yyyy>/<mm>/<media_id>.<ext>` y rechazo de `workspace_id` cruzado.

**Dependencies:** T02

**Files likely touched:**
- `internal/media/domain/media.go`
- `internal/media/domain/media_test.go`
- `internal/media/repository/postgres.go`
- `internal/media/repository/postgres_test.go`

**Estimated scope:** M

---

## T04: Implementar casos de uso/handlers de `media` y validar `MEDIA_NOT_CONFIRMED` en `items`

**Status:** Done

**Description:** Implementar `internal/media/application` y `internal/media/http` (`POST /v1/media/presign-upload`, `POST /v1/media/{mediaId}/confirm`, `GET /v1/media/{mediaId}/presign-download`), exigiendo actor humano (`403 FORBIDDEN_PERMISSION` para `integration_token` en escrituras porque `media_assets.created_by_user_id` es `NOT NULL`), ejecutando `HeadObject` siempre fuera de transacciones PostgreSQL y auditando en `audit_events`; conectar el validador `EnsureReadyMediaTx` dentro de `ItemService` (`CreateTx`/`UpdateTx` cuando `photoMediaId != nil`, devolviendo `409 MEDIA_NOT_CONFIRMED` si no existe o `status <> 'ready'`) y cablear en `cmd/api/main.go`. Completa `Phase 2A`.

**Acceptance criteria:**
- [x] `presign-upload` (`201 Created`) y `confirm` (`HeadObject` fuera de TX) rechazan `integration_token` con `403 FORBIDDEN_PERMISSION` y validan tamaño/`Content-Type` antes de marcar `ready`.
- [x] `GET /v1/media/{mediaId}/presign-download` (`inventory_read`) devuelve URL prefirmada solo cuando `status = 'ready'` en el `workspace_id` autorizado (`404 NOT_FOUND` en otro workspace).
- [x] Crear o actualizar un artículo con un `photoMediaId` inexistente o en `pending_upload` falla con `409 MEDIA_NOT_CONFIRMED`.

**Verification:**
- [x] Focused tests: `go test -count=1 -v ./internal/media/... ./internal/inventory/...`
- [x] Build or broader check: `go vet ./...; go build ./...`
- [x] Manual check: simular flujo completo de 3 pasos (`presign-upload` → `PUT` mock Garage → `confirm` → `POST /v1/items` con `photoMediaId`) verificando `201`, `200`, rechazo `409` previo y `403` con token externo.

**Dependencies:** T01, T03

**Files likely touched:**
- `internal/media/application/service.go`
- `internal/media/application/service_test.go`
- `internal/media/http/handler.go`
- `internal/inventory/application/item_service.go`
- `cmd/api/main.go`

**Estimated scope:** M

---

## C01: After T01-T04
- [x] Focused and full tests pass (`go test -count=1 -v ./...`)
- [x] `cmd/api` builds cleanly and `go vet ./...` passes
- [x] `GET /v1/auth/config` exposes `clientId`, Garage presigned flow (`HeadObject` outside DB tx) and `409 MEDIA_NOT_CONFIRMED` work end-to-end
- [x] User review is complete

---

## T05: Crear migración `0007_phase2_kardex_sync_hardening.sql` y extender `MovementService.RecordTx`

**Status:** Done

**Description:** Crear la migración aditiva `migrations/0007_phase2_kardex_sync_hardening.sql` (recreando `uq_mag_mov_op_sub` con `COALESCE(rfid_tag_id, '00000000-0000-0000-0000-000000000000'::uuid)` para sesiones RFID multi-tag bajo un mismo `operation_id`, y añadiendo a `sync_operation_receipts` columnas `resolved_at`, `resolution_kind`, `resolution_note`, `resolved_by_user_id`, `replacement_operation_id` + índice parcial `ix_mag_sor_unresolved`) actualizando `docs/database-schema.md`; y extender `MovementService.RecordTx` + `InsertMovement` para persistir `RestockOrderID`, `CycleCountID` y `ScanSessionID` ajustando `movementAccessRequirement` (`inventory_use` cuando `CycleCountID != nil` en `cycle_count_adjustment`; `inventory_use` o `rfid:ingest` cuando `ScanSessionID != nil`). Desbloquea `T06`–`T12` y `T16` sin colisiones ni falsos `403`.

**Acceptance criteria:**
- [x] `cmd/migrate` aplica `0007` de forma idempotente; `uq_mag_mov_op_sub` permite dos filas en `inventory_movements` con mismo `(operation_id, item_id, location_id, movement_kind)` si tienen distinto `rfid_tag_id`.
- [x] `RecordMovementInput` persiste `restock_order_id`, `cycle_count_id` y `scan_session_id` en PostgreSQL y mantiene la prohibición directa en `POST /v1/movements` para `cycle_count_adjustment` sin `CycleCountID` salvo `inventory_manage`.
- [x] `RecordTx` permite `inventory_use` cuando `CycleCountID != nil` y `inventory_use` o scope `rfid:ingest` cuando `ScanSessionID != nil`.

**Verification:**
- [x] Focused tests: `go test -count=1 -v ./internal/platform/db/... ./internal/inventory/... -run "TestMigration|TestMovement"`
- [x] Build or broader check: `go vet ./...; go run ./cmd/migrate; go build ./cmd/api`
- [x] Manual check: validar en PostgreSQL que `0007` está registrada en `magatzem.schema_migrations` y `docs/database-schema.md` refleja `uq_mag_mov_op_sub` y `sync_operation_receipts`.

**Dependencies:** T04

**Files likely touched:**
- `migrations/0007_phase2_kardex_sync_hardening.sql`
- `docs/database-schema.md`
- `internal/inventory/application/movement_service.go`
- `internal/inventory/repository/movement_repo.go`
- `internal/inventory/application/movement_service_test.go`

**Estimated scope:** M

---

## T06: Implementar `GET /v1/alerts/summary` y `POST /v1/templates/{profile}/apply`

**Status:** Done

**Description:** Implementar en `internal/inventory` las lecturas agregadas de alertas (`GET /v1/alerts/summary` devolviendo `outOfStockCount`, `lowStockCount`, `expiredCount`, `expiring30dCount`, `openIncidentsCount`, `pendingReviewCount` sobre `sync_operation_receipts` con `status IN ('conflict','rejected') AND resolved_at IS NULL` y fecha civil local del workspace) y el aplicador idempotente de plantillas iniciales por rubro (`POST /v1/templates/{profile}/apply` para `general`, `hardware_store`, `grocery`, `pharmacy`, `spare_parts`) mediante `template_item_code`, creando artículos, UOMs y ubicación base si faltan en una única transacción `WithTx` con `sync_change_log` (`entity_type = "item"`, `"item_uom"`, `"location"`) y `audit_events`. Habilita onboarding y alertas del tablero.

**Acceptance criteria:**
- [x] `GET /v1/alerts/summary` (`inventory_read`) calcula los 6 conteos exactos por `workspace_id` usando `localToday` del workspace para `expired` y `expiring30d` y excluye conflictos ya resueltos (`resolved_at IS NOT NULL`).
- [x] `POST /v1/templates/{profile}/apply` (`inventory_manage`) es idempotente por `template_item_code` y rechaza perfiles desconocidos con `400 VALIDATION_ERROR`.
- [x] Cada entidad creada por plantilla emite su evento `upsert` en `sync_change_log` y `audit_events` dentro de la misma transacción.

**Verification:**
- [x] Focused tests: `go test -count=1 -v ./internal/inventory/... -run "TestAlert|TestTemplate"`
- [x] Build or broader check: `go vet ./...; go build ./cmd/api`
- [x] Manual check: aplicar perfil `hardware_store` dos veces seguidas y consultar `GET /v1/alerts/summary` confirmando idempotencia y conteos exactos.

**Dependencies:** T05

**Files likely touched:**
- `internal/inventory/domain/templates.go`
- `internal/inventory/repository/alert_template_repo.go`
- `internal/inventory/application/alert_template_service.go`
- `internal/inventory/http/alert_template_handler.go`
- `cmd/api/main.go`

**Estimated scope:** M

---

## T07: Implementar vertical de incidencias rápidas en `internal/inventory`

**Status:** Done

**Description:** Implementar dominio, repositorio, casos de uso (`CreateTx`, `List`, `ResolveTx`) y handlers HTTP de incidencias rápidas (`POST /v1/incidents`, `GET /v1/incidents`, `PATCH /v1/incidents/{incidentId}/resolve`) en `internal/inventory`, aceptando `id` UUIDv7 opcional del cliente (para flujo offline con `depends_on_json`), validando `incidentType` (`damaged | missing_barcode | unlisted_item | quantity_mismatch | expired | unknown_rfid_tag`), referencias opcionales del workspace, `photoMediaId` confirmado (`409 MEDIA_NOT_CONFIRMED`), transiciones (`open -> resolved | dismissed`), `sync_change_log` (`entity_type = "incident"`) y `audit_events`, cableado en `cmd/api/main.go`. Habilita `T08`, `T10` y `T12`.

**Acceptance criteria:**
- [x] `POST /v1/incidents` (`inventory_use` o scope `rfid:ingest` vía uso interno) crea incidencias con `status = 'open'`, soporta `id` UUIDv7 opcional, valida `photoMediaId` `ready` (`409 MEDIA_NOT_CONFIRMED`) y rechaza referencias de otro workspace.
- [x] `PATCH /v1/incidents/{incidentId}/resolve` (`inventory_manage`) exige estado previo `open`, registra `resolvedByUserId`, `resolvedAt` y nota, y emite `sync_change_log` (`"incident"`) + `audit_events`.
- [x] `GET /v1/incidents` (`inventory_read`) soporta filtros `status` e `incidentType` con paginación estándar (`page`, `limit`, máx. `200`).

**Verification:**
- [x] Focused tests: `go test -count=1 -v ./internal/inventory/... -run TestIncident`
- [x] Build or broader check: `go vet ./...; go build ./cmd/api`
- [x] Manual check: crear incidencia con `photoMediaId` en `pending_upload` (`409`), confirmarlo, crear incidencia (`201`) y resolverla (`200`), verificando `sync_change_log`.

**Dependencies:** T05

**Files likely touched:**
- `internal/inventory/domain/operations.go`
- `internal/inventory/repository/incident_repo.go`
- `internal/inventory/application/incident_service.go`
- `internal/inventory/http/incident_handler.go`
- `cmd/api/main.go`

**Estimated scope:** M

---

## T08: Implementar vertical de conteos cíclicos con bloqueo de sobrantes caducables

**Status:** Done

**Description:** Implementar repositorio, casos de uso y handlers HTTP de conteos cíclicos (`POST /v1/cycle-counts`, `POST /v1/cycle-counts/{cycleCountId}/submit`) en `internal/inventory`: exige actor humano (`403 FORBIDDEN_PERMISSION` para `integration_token` por `started_by_user_id NOT NULL`), acepta `id` UUIDv7 opcional en apertura, y al enviar (`SubmitTx`) dentro de una única transacción `WithTx` ordenada determinísticamente por `(item_id ASC, location_id ASC)` toma el snapshot real de `stock_balances`, calcula `delta = countedQty - systemQtySnapshot`, rechaza con `422 BATCH_REQUIRED_FOR_POSITIVE_ADJUSTMENT` cualquier `delta > 0` sobre `expirable_consumable`, aplica ajustes mediante `MovementService.RecordTx` (`cycle_count_adjustment`, `CycleCountID = &cc.ID`) y emite `sync_change_log` (`entity_type = "cycle_count"`) + `audit_events`. Completa `Phase 2B`.

**Acceptance criteria:**
- [x] `POST /v1/cycle-counts` y `submit` (`inventory_use`, solo actor humano) rechazan `integration_token` con `403 FORBIDDEN_PERMISSION` y validan `locationId`/`abcScope` dentro del workspace.
- [x] `submit` genera movimientos `cycle_count_adjustment` con `cycle_count_id` vía `MovementService.RecordTx` para `consumable`/`reusable_asset` o mermas (`delta < 0`) en `expirable_consumable` (FEFO), dejando `unchanged` cuando `delta == 0`.
- [x] Cualquier línea con `delta > 0` en `expirable_consumable` revierte toda la transacción devolviendo `422 BATCH_REQUIRED_FOR_POSITIVE_ADJUSTMENT`.

**Verification:**
- [x] Focused tests: `go test -count=1 -v ./internal/inventory/... -run TestCycleCount`
- [x] Build or broader check: `go vet ./...; go build ./cmd/api`
- [x] Manual check: enviar conteo como miembro con solo `inventory_use` sobre `consumable` (`delta = +2`) y luego sobre `expirable_consumable` (`delta = +1`), confirmando ajuste en el primero y rechazo `422` en el segundo.

**Dependencies:** T07

**Files likely touched:**
- `internal/inventory/repository/cycle_count_repo.go`
- `internal/inventory/application/cycle_count_service.go`
- `internal/inventory/http/cycle_count_handler.go`
- `internal/inventory/application/cycle_count_service_test.go`
- `cmd/api/main.go`

**Estimated scope:** M

---

## C02: After T05-T08
- [x] Migration `0007` runs idempotently and `MovementService.RecordTx` passes RBAC/FK tests for cycle counts, restock orders, and RFID sessions
- [x] Alerts summary, idempotent starter templates, incidents (`MEDIA_NOT_CONFIRMED`), and cycle counts (`422 BATCH_REQUIRED_FOR_POSITIVE_ADJUSTMENT`) pass
- [x] `go vet ./...`, `go build ./...`, and `go test -count=1 -v ./...` pass
- [x] User review is complete

---

## T09: Implementar `GET /v1/restock/suggestions` y CRUD/envío de `restock_orders`

**Status:** Done

**Description:** Implementar en `internal/inventory` el cálculo de sugerencias de reposición (`GET /v1/restock/suggestions` agrupando artículos activos bajo `min_stock` por proveedor habitual con `suggestedQty = max(parLevel - currentQty, 0)`) y la gestión del ciclo previo a recepción de órdenes (`GET /v1/restock-orders`, `POST /v1/restock-orders`, `PUT /v1/restock-orders/{orderId}`, `POST /v1/restock-orders/{orderId}/send`), exigiendo actor humano en creación (`403 FORBIDDEN_PERMISSION` para `integration_token` por `created_by_user_id NOT NULL`), aceptando `id` UUIDv7 opcional en orden y líneas, validando `blindReceiving` (defecto `true`), importes monetarios exactos opcionales, `expectedVersion` (`409 VERSION_CONFLICT`) y emitiendo `sync_change_log` tanto de `entity_type = "restock_order"` como de `entity_type = "restock_order_item"` (incluyendo `delete` para líneas quitadas). Habilita `T10`.

**Acceptance criteria:**
- [x] `GET /v1/restock/suggestions` (`inventory_read`) suma saldos por artículo en el workspace y agrupa ítems con `suggestedQty > 0` por `preferredSupplierId`.
- [x] `POST`/`PUT /v1/restock-orders` (`inventory_manage`, actor humano) validan líneas `requestedQty > 0`, `expectedVersion` (`409 VERSION_CONFLICT`) y emiten `sync_change_log` de `"restock_order"` y `"restock_order_item"`.
- [x] `POST /v1/restock-orders/{orderId}/send` transiciona `draft -> sent`, fija `orderedAt`, incrementa `version` y escribe `sync_change_log` + `audit_events`.

**Verification:**
- [x] Focused tests: `go test -count=1 -v ./internal/inventory/... -run TestRestockOrder`
- [x] Build or broader check: `go vet ./...; go build ./cmd/api`
- [x] Manual check: crear orden desde sugerencias, editar líneas con `expectedVersion`, marcar `sent` y comprobar `409` al reenviar versión obsoleta y `sync_change_log` para orden y líneas.

**Dependencies:** T05

**Files likely touched:**
- `internal/inventory/repository/restock_repo.go`
- `internal/inventory/application/restock_service.go`
- `internal/inventory/http/restock_handler.go`
- `internal/inventory/application/restock_service_test.go`
- `cmd/api/main.go`

**Estimated scope:** M

---

## T10: Implementar recepción física y recepción a ciegas (`POST /v1/restock-orders/{orderId}/receive`)

**Status:** Done

**Description:** Implementar el caso de uso y handler `ReceiveTx` (`POST /v1/restock-orders/{orderId}/receive`, permiso `inventory_use`, actor humano) en `internal/inventory`: valida estado `sent` (o `receiving`), calcula `discrepancyQty = countedQty - requestedQty` cuando `blindReceiving = true` (o cantidad recibida explícita), ordena líneas por `(item_id ASC, destination_location_id ASC)` dentro de una única transacción `WithTx` invocando `MovementService.RecordTx` (`purchase_in`, `RestockOrderID = &order.ID`, exigiendo `batchCode` + `expiresAt` finito para `expirable_consumable` y permitiendo `unitCost` + `currency` opcionales), abre automáticamente una incidencia `quantity_mismatch` si `discrepancyQty != 0`, transiciona la orden a `received` y emite `sync_change_log` (`"restock_order"`, `"restock_order_item"`, `"incident"`). Completa `Phase 2C`.

**Acceptance criteria:**
- [x] Recibir con `blindReceiving = true` calcula `discrepancyQty = countedQty - requestedQty` y, si es distinta de cero, crea una incidencia `quantity_mismatch` (`entity_type = "incident"`).
- [x] Cada línea con `countedQty > 0` registra `purchase_in` en Kardex con `restock_order_id` vía `MovementService.RecordTx`, rechazando `expirable_consumable` sin `batchCode`/`expiresAt`.
- [x] Todo ocurre en una única `WithTx` (rechazando `integration_token` con `403`), incrementando `version` y emitiendo `sync_change_log` de orden, líneas e incidencia.

**Verification:**
- [x] Focused tests: `go test -count=1 -v ./internal/inventory/... -run TestRestockReceive`
- [x] Build or broader check: `go vet ./...; go build ./cmd/api`
- [x] Manual check: recibir a ciegas una orden de 10 unidades reportando 8 recibidas y comprobar `+8` en Kardex (con `restock_order_id`) y 1 incidencia `quantity_mismatch` abierta.

**Dependencies:** T07, T09

**Files likely touched:**
- `internal/inventory/application/restock_service.go`
- `internal/inventory/repository/restock_repo.go`
- `internal/inventory/http/restock_handler.go`
- `internal/inventory/application/restock_service_test.go`

**Estimated scope:** M

---

## C03: After T09-T10
- [x] Focused and full tests pass (`go test -count=1 -v ./...`)
- [x] `cmd/api` builds cleanly and `go vet ./...` passes
- [x] Supplier restock suggestions, order lifecycle (`draft -> sent -> received`), blind receiving discrepancies, and Kardex `purchase_in` entries are verified
- [x] User review is complete

---

## T11: Implementar dominio, repositorio y HTTP de `rfid_tags` en `internal/rfid`

**Status:** Done

**Description:** Implementar el componente hexagonal `internal/rfid/{domain,repository,application,http}` para la gestión de etiquetas RFID UHF/NFC (`POST /v1/rfid/tags`, `GET /v1/rfid/tags/{epc}`, `PATCH /v1/rfid/tags/{tagId}`): validación pura en `domain` de `tagType` (`uhf | nfc`), `targetType` (`item_unit | item_uom_pack | batch | reusable_asset | location`) y regla `ck_mag_rfid_target` (sin imports de `net/http`/`pgx`), soporte de `id` UUIDv7 opcional del cliente, detección de duplicados de `epc`/`tid` devolviendo `409 DUPLICATE_EPC`, control optimista `expectedVersion`, RBAC (`inventory_manage`, `inventory_read` o scope `rfid:ingest` en lookup), `sync_change_log` (`entity_type = "rfid_tag"`) y cableado en `cmd/api/main.go`. Habilita `T12`.

**Acceptance criteria:**
- [x] `internal/rfid/domain` compila sin imports de `net/http` ni `pgx` y valida todas las combinaciones de `targetType` antes de tocar PostgreSQL.
- [x] Registrar o actualizar un `epc` o `tid` ya existente en el workspace devuelve `409 DUPLICATE_EPC`, y `PATCH /v1/rfid/tags/{tagId}` exige `expectedVersion` (`409 VERSION_CONFLICT`).
- [x] `GET /v1/rfid/tags/{epc}` acepta permiso humano `inventory_read` o `integration_token` con scope `rfid:ingest` dentro del mismo `workspace_id`.

**Verification:**
- [x] Focused tests: `go test -count=1 -v ./internal/rfid/...`
- [x] Build or broader check: `go vet ./...; go build ./cmd/api`
- [x] Manual check: vincular una etiqueta UHF a un `batch` y otra NFC a una `location`, consultarlas por EPC con `integration_token` (`rfid:ingest`) y verificar `409 DUPLICATE_EPC` al duplicar.

**Dependencies:** T05

**Files likely touched:**
- `internal/rfid/domain/rfid.go`
- `internal/rfid/repository/postgres.go`
- `internal/rfid/application/service.go`
- `internal/rfid/http/handler.go`
- `cmd/api/main.go`

**Estimated scope:** M

---

## T12: Implementar ingesta en ráfagas `POST /v1/rfid/scan-sessions` (4 direcciones, deduplicación e incidencias no bloqueantes)

**Status:** Done

**Description:** Implementar `POST /v1/rfid/scan-sessions` (`inventory_use` o scope `rfid:ingest`) en `internal/rfid` dentro de una sola `WithTx`: idempotencia por `(workspace_id, operation_id)`, deduplicación por `(session_id, epc)` (`firstSeenAt`, `lastSeenAt`, `readCount`), resolución de tags contra `rfid_tags` (calculando cantidad: `1` para `item_unit`/`reusable_asset`/`batch`, `factor_to_base` para `item_uom_pack`; registrando sin movimiento `location` y rechazando tags con `status <> 'active'`), despacho según `direction` (`in` → `purchase_in`, `out` → `usage_out`, `transfer` → `transfer_out` hacia `targetLocationId`, `cycle_count` → delta por `(item_id, location_id)` marcando `rejected` ante sobrante caducable sin lote) invocando `MovementService.RecordTx` (`ScanSessionID` + `RFIDTagID`), actualización de `last_seen_at` y registro de EPC no encontrados como incidencias `unknown_rfid_tag` (`status = 'partial_error'`). Completa `Phase 2D`.

**Acceptance criteria:**
- [x] Una ráfaga con lecturas repetidas del mismo `epc` deduplica a 1 `external_scan_event` con `readCount > 1`, soporta 2+ tags del mismo ítem bajo el mismo `operationId` (`uq_mag_mov_op_sub` de `0007`) y actualiza `rfid_tags.last_seen_at`.
- [x] Un `epc` no registrado crea una incidencia `unknown_rfid_tag` (`unknown_epc`) con `resolution = 'unknown_tag'` y `status = 'partial_error'` sin revertir los movimientos válidos ni fallar con `integration_token` (`rfid:ingest`).
- [x] Reenviar la misma sesión con el mismo `operationId` es idempotente y nunca duplica movimientos ni sesiones.

**Verification:**
- [x] Focused tests: `go test -count=1 -v ./internal/rfid/... -run TestScanSession`
- [x] Build or broader check: `go vet ./...; go build ./cmd/api`
- [x] Manual check: enviar ráfaga de 4 lecturas (2 del mismo tag `item_unit`, 1 de otro tag del mismo ítem y 1 EPC desconocido) con token `rfid:ingest` verificando 2 movimientos creados y 1 incidencia `unknown_rfid_tag`.

**Dependencies:** T07, T11

**Files likely touched:**
- `internal/rfid/domain/scan_session.go`
- `internal/rfid/repository/postgres.go`
- `internal/rfid/application/scan_service.go`
- `internal/rfid/application/scan_service_test.go`
- `internal/rfid/http/handler.go`

**Estimated scope:** M

---

## C04: After T11-T12
- [x] Focused and full tests pass (`go test -count=1 -v ./...`)
- [x] `cmd/api` builds cleanly and `go vet ./...` passes
- [x] RFID tag lifecycle (`409 DUPLICATE_EPC`), all 4 `direction` modes, multi-tag `uq_mag_mov_op_sub`, `rfid:ingest` scope, and non-blocking `unknown_rfid_tag` incidents are verified
- [x] User review is complete

---

## T13: Implementar dominio puro `internal/analytics/domain` (ABC, ROP/EOQ y 4 KPIs)

**Status:** Done

**Description:** Implementar `internal/analytics/domain` sin imports de `net/http` ni `pgx`, traduciendo exactamente las derivaciones de `docs/database-schema.md` §3 y `docs/investigacion-inicial.md` §4/§8: clasificación ABC (`80/15/5`), cálculo ROP (`consumo_diario * (lead_time + safety_stock_days)`), cálculo EOQ (`sqrt(2*D*S/H)` solo cuando `S` y `H` están informados), los 4 KPIs semanales (`daysOfInventoryOnHand`, `categoryAStockoutPct`, `deadStockCount`, `deadStockValue`, `gmroi`) y `costCoveragePct`, evitando `float64` para montos monetarios y protegiendo divisiones por cero. Habilita `T14`.

**Acceptance criteria:**
- [x] `internal/analytics/domain` compila con cero imports de `net/http` o `pgx` y serializa montos monetarios exactos (`string` con 2 decimales + `currency`).
- [x] La clasificación ABC asigna cortes acumulados `<= 80%` (`A`), `<= 95%` (`B`) y `> 95%` (`C`), y `EOQ` retorna `nil` cuando `orderingCost` o `holdingCostAnnual` faltan o son `<= 0`.
- [x] Pruebas de tabla cubren catálogos vacíos, división por cero en DOH/GMROI y cobertura parcial de costes (`costCoveragePct`).

**Verification:**
- [x] Focused tests: `go test -count=1 -v ./internal/analytics/domain/...`
- [x] Build or broader check: `go vet ./...`
- [x] Manual check: validar un conjunto de 10 SKUs contra los cortes `80/15/5` y el ejemplo ROP (`5 * 7 + 15 = 50`).

**Dependencies:** None

**Files likely touched:**
- `internal/analytics/domain/analytics.go`
- `internal/analytics/domain/abc.go`
- `internal/analytics/domain/analytics_test.go`

**Estimated scope:** M

---

## T14: Implementar repositorio SQL y handlers HTTP de `internal/analytics`

**Status:** Done

**Description:** Implementar `internal/analytics/{repository,application,http}` para los 3 endpoints de analítica (`GET /v1/analytics/weekly-kpis`, `GET /v1/analytics/abc?windowDays=90|180`, `GET /v1/analytics/replenishment-recommendations`), leyendo exclusivamente del Kardex (`inventory_movements`), `stock_balances`, `items` y `suppliers` filtrados por `workspace_id`, exigiendo permiso `analytics_read` en `WorkspaceRBAC` y cableando en `cmd/api/main.go`. Completa `Phase 2E`.

**Acceptance criteria:**
- [x] Las 3 rutas exigen `analytics_read` (`403 FORBIDDEN_PERMISSION` para miembros sin `analytics_read` o `integration_tokens` sin permiso) y aíslan datos por `workspace_id`.
- [x] `GET /v1/analytics/abc` valida `windowDays` (`90` o `180`, defecto `90`) devolviendo `400 VALIDATION_ERROR` ante valores inválidos.
- [x] Pruebas de integración contra `DATABASE_URL` siembran movimientos Kardex reales en un workspace aislado y verifican KPIs, clasificación ABC y recomendaciones ROP/EOQ.

**Verification:**
- [x] Focused tests: `go test -count=1 -v ./internal/analytics/...`
- [x] Build or broader check: `go vet ./...; go build ./cmd/api`
- [x] Manual check: consultar `GET /v1/analytics/weekly-kpis` con miembro sin `analytics_read` (`403`) y con miembro con `analytics_read` (`200`).

**Dependencies:** T13

**Files likely touched:**
- `internal/analytics/repository/postgres.go`
- `internal/analytics/application/service.go`
- `internal/analytics/application/service_test.go`
- `internal/analytics/http/handler.go`
- `cmd/api/main.go`

**Estimated scope:** M

---

## C05: After T13-T14
- [x] Focused and full tests pass (`go test -count=1 -v ./...`)
- [x] `internal/analytics/domain` has zero `net/http` or `pgx` imports and `cmd/api` builds cleanly
- [x] Weekly 4 KPIs, ABC (`80/15/5`), and ROP/EOQ endpoints enforce `analytics_read` and match PostgreSQL Kardex data
- [x] User review is complete

---

## T15: Extender `GET /v1/sync/snapshot` (13 entidades) y habilitar las 9 acciones de Fase 2 en `POST /v1/sync/operations`

**Status:** Done

**Description:** Extender `internal/sync` para que `GET /v1/sync/snapshot` (`WithRepeatableReadTx`) incluya `rfidTags`, `movements` (ventana reciente configurable, defecto 90 días / máx. 2000 filas), `restockOrders`, `restockOrderItems`, `cycleCounts` e `incidents` cubriendo las 13 entidades de `docs/database-schema.md` §4.1, y ampliar `OperationsService` para despachar las 9 acciones offline de Fase 2 (`ApplyStarterTemplate`, `SubmitCycleCount`, `CreateIncident`, `ResolveIncident`, `UpsertRestockOrder`, `SendRestockOrder`, `ReceiveRestockOrder`, `RegisterRfidTag`, `UpdateRfidTag`) mediante interfaces estrechas hacia `inventory/application` y `rfid/application`, manteniendo idempotencia en `sync_operation_receipts`. Habilita `T16`.

**Acceptance criteria:**
- [x] `GET /v1/sync/snapshot` devuelve las 13 colecciones de entidades en una sola transacción `REPEATABLE READ` consistente con `cursor`.
- [x] `POST /v1/sync/operations` procesa las 19 acciones offline v1 (`10` Fase 1 + `9` Fase 2), mapeando `BATCH_REQUIRED_FOR_POSITIVE_ADJUSTMENT`, `DUPLICATE_EPC` y `MEDIA_NOT_CONFIRMED` a recibos `conflict`/`rejected` individuales sin abortar el lote.
- [x] `internal/sync` continúa sin importar ningún paquete `repository/` de `inventory` ni de `rfid`, y cada vertical emite exactamente el `entity_type` canónico de la tabla de contratos.

**Verification:**
- [x] Focused tests: `go test -count=1 -v ./internal/sync/...`
- [x] Build or broader check: `go vet ./...; go build ./cmd/api`
- [x] Manual check: enviar un lote sync mixto con `CreateIncident` + `SubmitCycleCount` (sobrante caducable) + `ReceiveRestockOrder`, verificando recibos `applied` y `conflict` e idempotencia al reintentar.

**Dependencies:** T06, T08, T10, T12

**Files likely touched:**
- `internal/sync/domain/sync.go`
- `internal/sync/repository/postgres.go`
- `internal/sync/application/read_service.go`
- `internal/sync/application/operations_service.go`
- `internal/sync/application/operations_service_test.go`

**Estimated scope:** M

---

## T16: Implementar `GET /v1/sync/stream` (SSE) y `POST /v1/sync/conflicts/{operationId}/resolve` (*online-only*)

**Status:** Done

**Description:** Implementar el canal SSE opcional `GET /v1/sync/stream` (`inventory_read`, envío de eventos ligeros `sync_changed` con `id: <seq>` y `Last-Event-ID` sin payloads sensibles, `http.ResponseController.Flush()`, keep-alive periódico y cierre limpio al cancelar contexto/señal) y el endpoint *online-only* `POST /v1/sync/conflicts/{operationId}/resolve` (`inventory_manage`, `Idempotency-Key`, validando recibo previo `conflict`/`rejected` en `sync_operation_receipts`, persistiendo columnas `resolved_*` de migración `0007` y auditando en `audit_events`), añadiendo `requiresSnapshot` en `/v1/sync/changes`, actualizando `docs/api-v1.md` §2.9 y cableando en `cmd/api/main.go`. Habilita `T17`.

**Acceptance criteria:**
- [x] `GET /v1/sync/stream` emite `Content-Type: text/event-stream`, respeta `Last-Event-ID`, no incluye datos sensibles ni payloads de negocio y termina inmediatamente cuando el cliente cierra o el servidor apaga.
- [x] `POST /v1/sync/conflicts/{operationId}/resolve` exige `inventory_manage` (`403 FORBIDDEN_PERMISSION` si falta), toma `operationId` del path y acepta `{ resolution: "retry"|"discard", note?, replacementOperationId? }`, persiste `resolved_at` en `sync_operation_receipts` de forma idempotente y audita en `audit_events`.
- [x] `docs/api-v1.md` §2.9 documenta `/v1/sync/conflicts/{operationId}/resolve` y `requiresSnapshot` en paridad exacta con el código.

**Verification:**
- [x] Focused tests: `go test -count=1 -v ./internal/sync/...`
- [x] Build or broader check: `go vet ./...; go build ./cmd/api`
- [x] Manual check: conectar cliente SSE de prueba con `Last-Event-ID`, disparar mutación en inventario, verificar `sync_changed` y resolver un conflicto `INSUFFICIENT_STOCK` comprobando que `pendingReviewCount` baja en `GET /v1/alerts/summary`.

**Dependencies:** T15

**Files likely touched:**
- `docs/api-v1.md`
- `internal/sync/repository/receipt_repo.go`
- `internal/sync/application/conflict_service.go`
- `internal/sync/http/handler.go`
- `cmd/api/main.go`

**Estimated scope:** M

---

## T17: Actualizar `internal/contracts` y verificar exportación determinista `cmd/export-contracts --check`

**Status:** Done

**Description:** Actualizar `internal/contracts` (`openapi.json`, `schemas.json`, `sync-operations.json`, `error-codes.json`) para cubrir el 100% de las rutas REST `/v1` de Fase 1 + Fase 2 (incluyendo `clientId` en `AuthPublicConfig`, `media`, `alerts`, `templates`, `incidents`, `cycle-counts`, `restock`, `rfid`, `analytics`, `sync/stream`, `sync/conflicts/{operationId}/resolve`), las 13 entidades en `SyncSnapshot` y las 19 acciones offline + 5 online-only de `docs/api-v1.md` §3; ejecutar `go run ./cmd/export-contracts` y validar `go run ./cmd/export-contracts --check` junto a la suite completa. Completa `Phase 2F` y el backend v1.

**Acceptance criteria:**
- [x] `contracts/api-v1/openapi.json`, `schemas.json` y `sync-operations.json` cubren todas las rutas de `cmd/api/main.go` y todas las acciones de `docs/api-v1.md` §3 sin deriva.
- [x] `go run ./cmd/export-contracts --check` termina con código `0` y salida JSON determinista entre corridas consecutivas.
- [x] `go vet ./...`, `go build ./...` y `go test -count=1 -v ./...` pasan al 100% sin advertencias.

**Verification:**
- [x] Focused tests: `go test -count=1 -v ./internal/contracts/... ./cmd/export-contracts/...`
- [x] Build or broader check: `go vet ./...; go test -count=1 -v ./...; go build ./...; go run ./cmd/export-contracts --check`
- [x] Manual check: confirmar que `contracts/api-v1/` está listo para *vendoring* en `D:\Github\magatzem\contracts\api-v1\`.

**Dependencies:** T14, T16

**Files likely touched:**
- `internal/contracts/openapi.go`
- `internal/contracts/schemas.go`
- `internal/contracts/sync_operations.go`
- `internal/contracts/contracts_test.go`
- `contracts/api-v1/` *(exportado vía `cmd/export-contracts`)*

**Estimated scope:** M

---

## C06: After T15-T17 (Cierre de Fase 2 — Backend v1 completo)
- [x] Focused and full tests pass (`go vet ./...`, `go test -count=1 -v ./...`, `go build ./...`)
- [x] `go run ./cmd/export-contracts --check` passes with zero drift
- [x] All endpoints and sync actions of `docs/api-v1.md` v1 are implemented, tested, and ready for client integration
- [x] User review is complete
