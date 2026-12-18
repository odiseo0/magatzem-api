# P-20261218-01-api-phase2-operations: Fase 2 de `magatzem-api` (OIDC `clientId`, Garage S3, Operaciones de Piso, RFID, Analítica y Sync Completo)

**Status:** Completed (Approved — 2026-12-18)
**Created:** 2026-12-18
**Updated:** 2026-12-18
**Task list:** [todo.md](todo.md)
**Plan previo relacionado:** [P-20261217-01-api-foundation](../P-20261217-01-api-foundation/plan.md) (`T01`–`T20` Done; pendiente cierre `C08`)

## Overview

Completar todos los módulos pendientes del contrato `docs/api-v1.md` sobre la fundación hexagonal de Fase 1 (`auth` Authentik OIDC, `workspaces` RBAC, `audit`, `inventory` catálogo/Kardex/FEFO, `sync` base y `contracts/api-v1/`), cerrando además los ajustes contractuales y transaccionales detectados antes de integrar Fase 2:

1. **Bootstrap OIDC PKCE + Garage S3 + vertical `media` (`Phase 2A`):** exponer `clientId` público en `GET /v1/auth/config`, añadir cliente S3 (`aws-sdk-go-v2/service/s3`) tras interfaz `ObjectStore` con `UsePathStyle: true` y compatibilidad SigV4 con Garage, implementar `/v1/media/presign-upload`, `/v1/media/{mediaId}/confirm` (`HeadObject` fuera de transacción DB) y `/v1/media/{mediaId}/presign-download`, y validar `409 MEDIA_NOT_CONFIRMED` al referenciar `photoMediaId` en artículos o incidencias.
2. **Endurecimiento de esquema/Kardex + Operaciones de piso (`Phase 2B`–`2C`):** migración aditiva `0007_phase2_kardex_sync_hardening.sql` (desglose por `rfid_tag_id` en `uq_mag_mov_op_sub` + estado de resolución en `sync_operation_receipts`), extensión de `MovementService.RecordTx` (`RestockOrderID`, `CycleCountID`, `ScanSessionID` y permisos exactos por canal), `GET /v1/alerts/summary`, plantillas iniciales idempotentes (`POST /v1/templates/{profile}/apply`), incidencias rápidas (<10 s con foto), conteos cíclicos (`422 BATCH_REQUIRED_FOR_POSITIVE_ADJUSTMENT` en sobrantes caducables), sugerencias de reposición y órdenes con **recepción a ciegas** (`discrepancyQty` + incidencia automática `quantity_mismatch`).
3. **Etiquetas RFID UHF/NFC e ingesta de ráfagas (`Phase 2D`):** vertical hexagonal `internal/rfid` para CRUD/lookup de `rfid_tags` (`409 DUPLICATE_EPC`) e ingesta idempotente `POST /v1/rfid/scan-sessions` (cubriendo `in`, `out`, `transfer`, `cycle_count`), deduplicación por `(session_id, epc)`, creación de movimientos vía `MovementService.RecordTx` y registro no bloqueante de etiquetas desconocidas como incidencias `unknown_rfid_tag`.
4. **Motor analítico (`Phase 2E`):** vertical hexagonal `internal/analytics` con dominio puro (sin `net/http`/`pgx`) para los 4 KPIs semanales (`DOH`, `% Stockout A`, Stock Muerto `> 90d`, `GMROI` + `costCoveragePct`), clasificación ABC (`80/15/5`) y recomendaciones ROP/EOQ.
5. **Sync completo v1, SSE, resolución de conflictos y contratos (`Phase 2F`):** extender `GET /v1/sync/snapshot` (`REPEATABLE READ`) a las 13 entidades de dominio, habilitar las 9 acciones offline de Fase 2 en `POST /v1/sync/operations`, añadir `GET /v1/sync/stream` (SSE liviano con `Last-Event-ID`), implementar `POST /v1/sync/conflicts/{operationId}/resolve` (*online-only* alineado 1:1 con `magatzem`), y re-exportar + verificar `contracts/api-v1/`.

### Alcance explícitamente fuera de este plan

- Cualquier código cliente Rust/GPUI/SQLite (pertenece exclusivamente al repositorio hermano `magatzem`).
- Pruebas contra hardware físico real (lectores/arcos UHF, lectores NFC, impresoras térmicas) o contra despliegues productivos remotos; se verificará con pruebas unitarias e integración contra PostgreSQL (`DATABASE_URL`) y servidores HTTP/S3 mock locales en proceso.

## Source of Truth

- Guía del repositorio e invariantes: [AGENTS.md](../../AGENTS.md)
- Reglas de planificación y checks arquitectónicos: [tasks/README.md](../README.md)
- Índice y gobernanza de contratos: [docs/README.md](../../docs/README.md)
- Arquitectura hexagonal, Garage S3, RFID y Sync: [docs/architecture.md](../../docs/architecture.md)
- Esquema físico PostgreSQL y derivaciones analíticas: [docs/database-schema.md](../../docs/database-schema.md)
- Contrato HTTP REST `/v1`, errores y operaciones Sync: [docs/api-v1.md](../../docs/api-v1.md)
- Fuente de verdad funcional (4 momentos, FEFO, Kardex, ABC/ROP/EOQ/KPIs): [docs/investigacion-inicial.md](../../docs/investigacion-inicial.md)

### Toolchain y referencias oficiales verificadas (`docs-first-framework-code`)

- **Toolchain detectado:** Go `1.26` (`go.mod`) / `go1.27.5 windows/amd64` en `C:\Program Files\Go\bin\go.exe`.
  - Nota PowerShell 5.1: anteponer `$env:PATH = "C:\Program Files\Go\bin;$env:PATH"` si `go` no está en `PATH`.
  - Nota `-race`: localmente en Windows con `CGO_ENABLED=0` sin compilador C se verifica con `go test -count=1 -v ./...`; la ejecución con `-race` corre en entorno/CI con CGO habilitado.
- **Go 1.22+ `net/http.ServeMux` y `http.ResponseController.Flush` (SSE):** https://pkg.go.dev/net/http#ServeMux y https://pkg.go.dev/net/http#ResponseController
- **`pgx/v5` (`BeginTx`, `pgx.RepeatableRead`, `SELECT ... FOR UPDATE`):** https://pkg.go.dev/github.com/jackc/pgx/v5
- **`aws-sdk-go-v2/service/s3` y `PresignClient` con `BaseEndpoint` + `UsePathStyle` para Garage S3:** https://pkg.go.dev/github.com/aws/aws-sdk-go-v2/service/s3#NewPresignClient y https://garagehq.deuxfleurs.fr/documentation/connect/apps/ (evitando cabeceras de checksum flexibles incompatibles al prefirmar para Garage).

## Architecture Decisions

1. **Propiedad por componente y límites hexagonales:**
   - `internal/auth` + `internal/platform/config`: añade `AUTHENTIK_CLIENT_ID` (con fallback a `AUTHENTIK_AUDIENCE`) y expone `clientId` en `AuthPublicConfig` (`GET /v1/auth/config`) para el flujo PKCE de clientes nativos.
   - `internal/platform/storage`: cliente Garage S3 (`aws-sdk-go-v2/service/s3`) tras interfaz `ObjectStore`, redactando `GARAGE_ACCESS_KEY_ID` y `GARAGE_SECRET_ACCESS_KEY` en `LogValue()`/`String()`.
   - `internal/media/{domain,application,repository,http}`: gestiona `media_assets` y exporta `EnsureReadyMediaTx(ctx, tx, workspaceID, mediaID)` consumido por `inventory` (`ItemService` e `IncidentService`) mediante interfaz estrecha (jamás importando `media/repository`).
   - `internal/inventory/{domain,application,repository,http}`: extiende `MovementService.RecordTx` (`RestockOrderID`, `CycleCountID`, `ScanSessionID` + reglas RBAC por canal) e implementa alertas, plantillas, incidencias, conteos cíclicos, sugerencias y órdenes de reposición + recepción a ciegas. **Toda mutación de stock** pasa por `MovementService.RecordTx`.
   - `internal/rfid/{domain,application,repository,http}`: gestiona `rfid_tags` e ingesta `external_scan_sessions` / `external_scan_events`. Invoca `MovementService.RecordTx` y creación de incidencias `unknown_rfid_tag` mediante interfaces estrechas hacia `inventory/application` (jamás importa `inventory/repository`).
   - `internal/analytics/{domain,application,repository,http}`: dominio 100% puro para ABC (`80/15/5`), ROP, EOQ, DOH, `% Stockout A`, Stock Muerto (`> 90d`), GMROI y `costCoveragePct`. Usa representación decimal exacta (`math/big.Rat` o enteros en centavos para dinero, nunca `float64` para montos monetarios).
   - `internal/sync/{domain,application,repository,http}`: extiende `ReadService` (`snapshot` de las 13 entidades en `REPEATABLE READ`), `OperationsService` (despacho de las 9 acciones offline de Fase 2), añade `StreamHandler` (`GET /v1/sync/stream`) y `ResolveConflict` (`POST /v1/sync/conflicts/{operationId}/resolve`, *online-only*).
   - `internal/contracts` + `cmd/export-contracts` + `contracts/api-v1/`: actualiza OpenAPI, schemas, códigos de error y catálogo de operaciones v1 y valida con `--check`.
2. **Actor humano obligatorio en tablas con `NOT NULL REFERENCES magatzem.users(id)`:**
   - En `migrations/0001` y `0002`, `media_assets.created_by_user_id`, `restock_orders.created_by_user_id` y `cycle_counts.started_by_user_id` son `NOT NULL`.
   - Por ello, `POST /v1/media/presign-upload`, `POST /v1/media/{mediaId}/confirm`, `POST /v1/cycle-counts`, `POST /v1/cycle-counts/{id}/submit`, `POST /v1/restock-orders`, `PUT /v1/restock-orders/{id}`, `POST /v1/restock-orders/{id}/send` y `POST /v1/restock-orders/{id}/receive` requieren un `Principal` humano (`principal.Kind == PrincipalHuman` con `UserID != nil`) y rechazan explícitamente `integration_token` con `403 FORBIDDEN_PERMISSION` antes de tocar PostgreSQL (nunca provocando `500` por violación `NOT NULL`).
3. **Migración aditiva `0007_phase2_kardex_sync_hardening.sql` (cierre de 2 bugs reales de esquema) y reglas de `MovementService.RecordTx`:**
   - **Bug de índice `uq_mag_mov_op_sub`:** `migrations/0003` indexa `(workspace_id, operation_id, item_id, location_id, movement_kind, COALESCE(batch_id, nil))`. Una sesión RFID (`POST /v1/rfid/scan-sessions`) con 2 o más tags `item_unit` distintos del mismo artículo/ubicación y mismo `operation_id` chocaría con ese índice único. `0007` recrea `uq_mag_mov_op_sub` añadiendo `COALESCE(rfid_tag_id, '00000000-0000-0000-0000-000000000000'::uuid)` y actualiza `docs/database-schema.md`.
   - **Estado de resolución en `sync_operation_receipts`:** `0007` añade `resolved_at timestamptz`, `resolution_kind text` (`'retry'|'discard'`), `resolution_note text`, `resolved_by_user_id uuid`, `replacement_operation_id uuid` + índice parcial `ix_mag_sor_unresolved` (`WHERE status IN ('conflict', 'rejected') AND resolved_at IS NULL`) para alimentar `GET /v1/alerts/summary` (`pendingReviewCount`) y `POST /v1/sync/conflicts/{operationId}/resolve`.
   - **RBAC y trazabilidad en `MovementService.RecordTx`:** `RecordMovementInput` añade `RestockOrderID`, `CycleCountID`, `ScanSessionID` (persistidos en `InsertMovement`). Cuando `CycleCountID != nil` con `cycle_count_adjustment`, permite `inventory_use` (llamadas directas a `POST /v1/movements` mantienen `inventory_manage`). Cuando `ScanSessionID != nil`, permite permiso humano `inventory_use` o scope `rfid:ingest` de `integration_token`.
4. **Transaccionalidad, bloqueo determinista y llamadas externas fuera de TX:**
   - En `POST /v1/media/presign-upload`: inserta registro `pending_upload` en `WithTx` y **cierra la TX** antes de generar la URL prefirmada.
   - En `POST /v1/media/{mediaId}/confirm`: lee `media_assets` en lectura breve, llama a `ObjectStore.HeadObject` en Garage **fuera de cualquier TX PostgreSQL**, valida existencia/tamaño/`Content-Type` y abre una única `db.WithTx` para `SELECT ... FOR UPDATE` sobre `media_assets` y transicionar a `ready` + `audit_events`.
   - En `submit` de conteo cíclico, `receive` de reposición y `scan-sessions` RFID: una sola `db.WithTx` ordenando deterministicamente las operaciones por `(item_id ASC, location_id ASC)` antes de invocar `MovementService.RecordTx`.
5. **Tabla canónica de `entity_type` en `sync_change_log` y alineación contractual con `magatzem`:**
   - Todos los verticales deben emitir exactamente el `entity_type` esperado por `magatzem-sync/src/mapper.rs`:

| Entidad PostgreSQL | `entity_type` en `sync_change_log` |
|---|---|
| `locations` | `"location"` |
| `suppliers` | `"supplier"` |
| `items` | `"item"` |
| `item_uoms` | `"item_uom"` |
| `stock_balances` | `"stock_balance"` |
| `batches` | `"batch"` |
| `rfid_tags` | `"rfid_tag"` |
| `inventory_movements` | `"inventory_movement"` |
| `restock_orders` | `"restock_order"` |
| `restock_order_items` | `"restock_order_item"` |
| `cycle_counts` | `"cycle_count"` |
| `incidents` | `"incident"` |
| `workspace_members` | `"workspace_member"` *(audience `'members'`)* |

   - `POST /v1/sync/conflicts/{operationId}/resolve` usa `{ resolution ("retry" | "discard"), note?, replacementOperationId? }` con `operationId` en path → `{ operationId, resolution, resolvedAt, pendingReviewCount }`.
   - `GET /v1/sync/changes` mantiene `cursor`, `nextCursor`, `hasMore`, `changes` y expone `requiresSnapshot: bool`.
   - `GET /v1/sync/snapshot` mantiene `generatedAt` como campo oficial en `contracts/api-v1/`.
6. **Archivos compartidos e integración ordenada:**
   - `internal/platform/config/config.go` (`T01` añade `AuthentikClientID`; `T02` añade configuración Garage S3).
   - `migrations/0007_phase2_kardex_sync_hardening.sql` y `internal/inventory/application/movement_service.go` (dueño: `T05`).
   - `cmd/api/main.go` (punto único de cableado HTTP; se actualiza secuencialmente al cerrar cada vertical).
   - `docs/api-v1.md`, `internal/contracts/*` y `contracts/api-v1/*` (dueño final: `T16`/`T17`).

## Dependency Order

```text
Phase 2A (OIDC clientId + Garage S3 + Media):
  T01 (clientId en /v1/auth/config; sin regenerar contracts/ aún)
  T02 (config Garage + platform/storage S3) -> T03 (media domain/repo)
  T01, T03 -> T04 (media service/HTTP + ItemService MEDIA_NOT_CONFIRMED) -> [C01]

Phase 2B (Migración 0007 + MovementService + Alertas/Plantillas/Incidencias/Conteos):
  T04 -> T05 (migración 0007 + RecordTx Restock/CycleCount/ScanSession + RBAC)
  T05 -> T06 (alerts/summary + starter templates)
  T05 -> T07 (incidents + id UUIDv7 cliente + photoMediaId) -> T08 (cycle_counts + actor humano + BATCH_REQUIRED) -> [C02]

Phase 2C (Reposición y Recepción a Ciegas):
  T05 -> T09 (restock suggestions + orders CRUD/send + sync_change_log items)
  T07, T09 -> T10 (blind receiving + Kardex + quantity_mismatch) -> [C03]

Phase 2D (RFID e Ingesta Externa):
  T05 -> T11 (rfid_tags CRUD + DUPLICATE_EPC)
  T07, T11 -> T12 (scan-sessions 4 direcciones + deduplicación + unknown_rfid_tag) -> [C04]

Phase 2E (Motor Analítico):
  T13 (analytics/domain puro: ABC, ROP/EOQ, 4 KPIs) -> T14 (analytics repo/service/HTTP) -> [C05]   [T13 puede iniciar en paralelo desde el principio]

Phase 2F (Sync Completo v1, SSE, Conflicto Escalado y Contratos):
  T06, T08, T10, T12 -> T15 (snapshot 13 entidades + 9 acciones sync/operations) -> T16 (SSE /v1/sync/stream + conflict resolve + docs)
  T14, T16 -> T17 (internal/contracts + export-contracts --check) -> [C06]
```

## Task List

### Phase 2A: OIDC `clientId`, Garage S3 y Vertical `media`
- [x] T01: Exponer `clientId` público en `GET /v1/auth/config` para flujo OIDC PKCE
- [x] T02: Configurar entorno Garage S3 e implementar cliente `internal/platform/storage` (`aws-sdk-go-v2`)
- [x] T03: Implementar dominio puro y repositorio PostgreSQL de `internal/media`
- [x] T04: Implementar casos de uso/handlers de `media` y validar `MEDIA_NOT_CONFIRMED` en `items`

### C01: OIDC `clientId`, Garage S3 y flujo presigned de `media` verificados
- [x] `GET /v1/auth/config` expone `clientId` y el servidor arranca con configuración Garage válida
- [x] `HeadObject` en `/confirm` ejecuta fuera de TX, se rechazan `integration_token` con `403`, y `ItemService` devuelve `409 MEDIA_NOT_CONFIRMED` ante fotos no confirmadas
- [x] `go vet ./...`, `go build ./...` y `go test -count=1 -v ./internal/auth/... ./internal/platform/... ./internal/media/... ./internal/inventory/...` pasan
- [x] Revisión y aprobación del usuario

### Phase 2B: Migración `0007`, Extensión de Kardex, Alertas, Plantillas, Incidencias y Conteos
- [x] T05: Crear migración `0007_phase2_kardex_sync_hardening.sql` y extender `MovementService.RecordTx`
- [x] T06: Implementar `GET /v1/alerts/summary` y `POST /v1/templates/{profile}/apply`
- [x] T07: Implementar vertical de incidencias rápidas en `internal/inventory`
- [x] T08: Implementar vertical de conteos cíclicos con bloqueo de sobrantes caducables

### C02: Migración `0007`, alertas, plantillas, incidencias y conteos cíclicos verificados
- [x] `cmd/migrate` aplica `0007` idempotente; `RecordTx` persiste `restock_order_id`/`cycle_count_id`/`scan_session_id` y aplica RBAC correcto por canal
- [x] `cycle-counts/submit` genera movimientos en Kardex en transacción única y devuelve `422 BATCH_REQUIRED_FOR_POSITIVE_ADJUSTMENT` ante sobrante caducable sin lote
- [x] `go vet ./...`, `go build ./...` y `go test -count=1 -v ./...` pasan
- [x] Revisión y aprobación del usuario

### Phase 2C: Reposición por Proveedor y Recepción a Ciegas
- [x] T09: Implementar `GET /v1/restock/suggestions` y CRUD/envío de `restock_orders`
- [x] T10: Implementar recepción física y recepción a ciegas (`POST /v1/restock-orders/{orderId}/receive`)

### C03: Reposición y recepción a ciegas verificadas
- [x] `go vet ./...`, `go build ./...` y `go test -count=1 -v ./internal/inventory/...` pasan
- [x] Recepción a ciegas calcula `discrepancyQty`, suma existencias/lotes FEFO al Kardex, crea `quantity_mismatch` cuando hay discrepancia y emite `sync_change_log` de orden y líneas
- [x] Revisión y aprobación del usuario

### Phase 2D: Etiquetas RFID e Ingesta Externa (`external_scan_sessions`)
- [x] T11: Implementar dominio, repositorio y HTTP de `rfid_tags` en `internal/rfid`
- [x] T12: Implementar ingesta en ráfagas `POST /v1/rfid/scan-sessions` (4 direcciones, deduplicación e incidencias no bloqueantes)

### C04: Vertical RFID e ingesta de ráfagas verificados
- [x] `go vet ./...`, `go build ./...` y `go test -count=1 -v ./internal/rfid/...` pasan
- [x] Deduplicación por `(session_id, epc)`, unicidad multi-tag en `uq_mag_mov_op_sub`, scope `rfid:ingest` y registro `unknown_rfid_tag` sin abortar el lote verificados
- [x] Revisión y aprobación del usuario

### Phase 2E: Motor Analítico (`ABC`, `ROP/EOQ` y 4 KPIs Semanales)
- [x] T13: Implementar dominio puro `internal/analytics/domain` (ABC, ROP/EOQ y 4 KPIs)
- [x] T14: Implementar repositorio SQL y handlers HTTP de `internal/analytics`

### C05: Motor analítico y KPIs semanales verificados
- [x] `internal/analytics/domain` tiene cero imports de `net/http` o `pgx` y cero uso de `float64` para montos monetarios
- [x] `go vet ./...`, `go build ./...` y `go test -count=1 -v ./internal/analytics/...` pasan exigiendo permiso `analytics_read`
- [x] Revisión y aprobación del usuario

### Phase 2F: Sync Completo v1, SSE, Conflicto Escalado y Exportación `contracts/api-v1/`
- [x] T15: Extender `GET /v1/sync/snapshot` (13 entidades) y habilitar las 9 acciones de Fase 2 en `POST /v1/sync/operations`
- [x] T16: Implementar `GET /v1/sync/stream` (SSE) y `POST /v1/sync/conflicts/{operationId}/resolve` (*online-only*)
- [x] T17: Actualizar `internal/contracts` y verificar exportación determinista `cmd/export-contracts --check`

### C06: Cierre de Fase 2 — API v1 Completa y Contratos Listos para `magatzem`
- [x] `go vet ./...`, `go build ./...`, `go test -count=1 -v ./...` y `go run ./cmd/export-contracts --check` pasan sin errores
- [x] Todos los endpoints de `docs/api-v1.md` §2.1–§2.9 y acciones §3 están implementados, cubiertos en `contracts/api-v1/` y alineados con `magatzem`
- [x] Revisión y aprobación final del usuario

## Risks and Mitigations

| Risk | Impact | Mitigation |
|---|---|---|
| Incompatibilidad SigV4 / checksums flexibles de `aws-sdk-go-v2` al prefirmar URLs para Garage S3 | High | Configurar `UsePathStyle: true`, `BaseEndpoint` explícito, evitar cabeceras de checksum flexibles en `PresignPutObject` según docs de Garage y probar contra servidor S3 mock. |
| Error `500` por `NOT NULL` en `created_by_user_id`/`started_by_user_id` si un `integration_token` invoca `media`, `cycle_counts` o `restock_orders` | High | Validar `principal.Kind == PrincipalHuman` explícitamente en capa de aplicación devolviendo `403 FORBIDDEN_PERMISSION` antes de tocar PostgreSQL, con tests negativos dedicados. |
| Colisión en `uq_mag_mov_op_sub` al registrar múltiples tags RFID del mismo artículo bajo una misma sesión | High | Migración `0007` añade `COALESCE(rfid_tag_id, nil)` a `uq_mag_mov_op_sub` en `T05`, cubierto con test de regresión en `T12`. |
| Bloqueo `403` erróneo en `MovementService.RecordTx` para `cycle-counts/submit` (`inventory_use`) o `scan-sessions` (`rfid:ingest`) | High | Parametrizar `movementAccessRequirement` en `T05` según `CycleCountID`/`ScanSessionID` manteniendo `inventory_manage` para ajustes manuales directos. |
| Mantener abierta una conexión/transacción PostgreSQL mientras `HeadObject` consulta Garage por red | High | Ejecutar `HeadObject` siempre **fuera** de `db.WithTx`, leyendo primero metadata sin bloqueo y abriendo la TX únicamente para actualizar a `ready`. |
| *Deadlocks* en `submit`, `receive` o `scan-sessions` con múltiples artículos | High | Ordenar todas las líneas/movimientos de forma determinista por `(item_id ASC, location_id ASC)` antes de invocar `MovementService.RecordTx`. |
| Conexiones SSE abiertas impidiendo el apagado ordenado (`srv.Shutdown`) | Medium | Enviar solo eventos ligeros (`sync_changed` con `id: <seq>` sin payloads sensibles) y salir del loop inmediatamente al cancelar `r.Context().Done()`. |
| Ausencia de `-race` en host Windows sin CGO (`CGO_ENABLED=0`) | Medium | Validar localmente con `go test -count=1 -v ./...` y exigir `go test -race ./...` en CI con CGO. |

## Open Questions (Resolved 2026-12-18)

1. **Fallback de `clientId` en `GET /v1/auth/config` (`T01`):** *Resuelto.* `AUTHENTIK_CLIENT_ID` es opcional con fallback automático a `AUTHENTIK_AUDIENCE`.
2. **Ventana histórica de `movements` en `GET /v1/sync/snapshot` (`T15`):** *Resuelto.* Últimos `90` días con tope de `2000` registros más recientes.
3. **Configuración por defecto de Garage S3 en desarrollo (`T02`):** *Resuelto.* `GARAGE_*` es opcional en desarrollo (`GARAGE_USE_PATH_STYLE=true` por defecto); si no está configurado, `cmd/api` arranca normalmente y `/v1/media/*` responde error controlado (`503`), ejecutando todas las pruebas de `storage`/`media` contra servidor HTTP S3 mock en proceso.
