# P-20261217-01-api-foundation: Fundación del Backend Autoritativo (`magatzem-api`)

**Status:** Completed
**Created:** 2026-12-17
**Updated:** 2026-12-18
**Task list:** [todo.md](todo.md)

## Overview

Inicializar el backend autoritativo `magatzem-api` (Go 1.22+ `net/http` stdlib + PostgreSQL `pgx/v5`) hasta completar la **Fase 1 de fundación**:

1. Módulo Go (`github.com/odiseo0/magatzem-api`) y plataforma base (`cmd/api`, `cmd/migrate`, `internal/platform/{config,db,httputil}`) con enrutado nativo `http.NewServeMux()`, `log/slog`, sobre uniforme de error y middlewares `RequestID`, `StructuredLogger`, `RecoverPanic`, `Auth` y `WorkspaceRBAC`.
2. Esquema físico v1 completo de PostgreSQL en `migrations/` ejecutado contra `DATABASE_URL` (esquema `magatzem`, validaciones `UUIDv7` RFC 9562, claves foráneas compuestas `(workspace_id, id)`, rol `magatzem_runtime` con `SELECT, INSERT` y trigger anti-`UPDATE`/`DELETE` sobre el Kardex inmutable `inventory_movements`, `stock_balances`, `batches`, `sync_change_log`, `sync_operation_receipts`, `media_assets`, `rfid_tags`, `external_scan_sessions`, `audit_events` y tablas operativas).
3. Primeros verticales hexagonales (`domain`, `application`, `repository`, `http`) para `auth`, `workspaces` (RBAC y `integration_tokens`), `audit` (registro transaccional), `inventory` (ubicaciones, proveedores, catálogo/Multi-UOM, movimientos Kardex con `SELECT ... FOR UPDATE`, FEFO automático, cuarentena de lotes y rechazo estricto de saldo negativo) y `sync` (`GET /v1/sync/snapshot` en `REPEATABLE READ`, `GET /v1/sync/changes` y `POST /v1/sync/operations` con idempotencia en `sync_operation_receipts`), respaldados por pruebas unitarias y de concurrencia (`go test -race ./...`).
4. Exportador autoritativo `cmd/export-contracts` con modo `--check` para generar y validar `contracts/api-v1/` (OpenAPI 3.1, esquemas JSON, catálogo de códigos de error y catálogo de operaciones de sync) para que el repositorio hermano `magatzem` pueda fijar (*vendor*) una copia verificada.

### Alcance explícitamente fuera de Fase 1 (diferido a Fase 2+)

- Cliente Garage S3 (`internal/platform/storage`) y handlers `media` (`POST /v1/media/presign-upload`, `POST /v1/media/{mediaId}/confirm`, `GET /v1/media/{mediaId}/presign-download`). La tabla `media_assets` sí se crea en `migrations/0001` para habilitar claves foráneas desde el inicio; no se crean paquetes Go vacíos.
- Endpoints y casos de uso de `rfid` (`POST /v1/rfid/tags`, `POST /v1/rfid/scan-sessions` con deduplicación de ráfagas), `analytics` (`weekly-kpis`, `abc`, `replenishment-recommendations`), `restock_orders`, `cycle_counts`, `incidents`, `starter_templates` y `GET /v1/sync/stream` (SSE). Sus tablas físicas sí se crean en `migrations/0002` para estabilizar el esquema v1.
- Cualquier código cliente Rust/GPUI/SQLite (pertenece exclusivamente al repositorio hermano `magatzem`) y pruebas con hardware físico real (lectores UHF/NFC, escáneres HID, cámara).

## Source of Truth

- Guía del repositorio e invariantes: [AGENTS.md](../../AGENTS.md)
- Reglas de planes y nomenclatura: [tasks/README.md](../README.md)
- Índice y gobernanza de contratos: [docs/README.md](../../docs/README.md)
- Arquitectura hexagonal, Garage, RFID y Sync: [docs/architecture.md](../../docs/architecture.md)
- Esquema físico PostgreSQL y derivaciones: [docs/database-schema.md](../../docs/database-schema.md)
- Contrato HTTP REST `/v1`, códigos de error y operaciones Sync: [docs/api-v1.md](../../docs/api-v1.md)
- Fuente de verdad funcional (4 momentos, FEFO, Kardex): [docs/investigacion-inicial.md](../../docs/investigacion-inicial.md)

### Referencias oficiales verificadas (`docs-first-framework-code`)

- **Toolchain detectado:** `go1.27.5 windows/amd64` en `C:\Program Files\Go\bin\go.exe` (directiva mínima `go 1.22` o superior requerida por `pgx/v5`, verificada en `go.mod`/`go.sum` durante `T01`).
- **Go 1.22+ `net/http.ServeMux` (métodos, wildcards y `r.PathValue`):** https://pkg.go.dev/net/http#ServeMux y https://go.dev/blog/routing-enhancements
- **Go stdlib `log/slog`:** https://pkg.go.dev/log/slog
- **`pgx/v5` y `pgxpool` (`BeginTx`, `pgx.TxOptions{IsoLevel: pgx.RepeatableRead}`):** https://pkg.go.dev/github.com/jackc/pgx/v5/pgxpool#Pool.BeginTx y https://pkg.go.dev/github.com/jackc/pgx/v5#TxOptions
- **PostgreSQL 16 aislamiento (`REPEATABLE READ`), bloqueo de fila (`SELECT ... FOR UPDATE`) y triggers `BEFORE UPDATE OR DELETE`:** https://www.postgresql.org/docs/16/transaction-iso.html, https://www.postgresql.org/docs/16/explicit-locking.html#LOCKING-ROWS y https://www.postgresql.org/docs/16/plpgsql-trigger.html
- **RFC 9562 §5.7 (layout de bits `UUIDv7`, versión `7` y variante `8/9/a/b`):** https://www.rfc-editor.org/rfc/rfc9562.html#section-5.7

## Architecture Decisions

1. **Propiedad por componente y fronteras hexagonales:**
   - `internal/platform/{config,db,httputil}` + `cmd/api` + `cmd/migrate`: infraestructura compartida, configuración, pool `pgx/v5`, ejecutor de migraciones y middlewares HTTP.
   - `internal/auth/{domain,application,repository,http}`: login, JWT de corta duración, rotación/revocación de `refresh_tokens` y resolución de `integration_tokens` (SHA-256).
   - `internal/workspaces/{domain,application,repository,http}` + `internal/audit/repository`: contexto de workspace, miembros y permisos RBAC (`owner`/`member`, *online-only*), emisión/revocación de `integration_tokens` y registro transaccional en `audit_events`.
   - `internal/inventory/{domain,application,repository,http}`: dominio puro sin imports de `net/http` ni `pgx`, CRUD de `locations`, `suppliers`, `items`/`item_uoms`, motor Kardex inmutable con `SELECT ... FOR UPDATE`, FEFO automático y cuarentena de lotes.
   - `internal/sync/{domain,application,repository,http}`: `snapshot` en `REPEATABLE READ`, lectura incremental `changes` y despacho por lotes `operations` con idempotencia en `sync_operation_receipts`. Invoca casos de uso públicos de `inventory/application` mediante interfaces estrechas (jamás importa `inventory/repository`).
   - `internal/contracts` + `cmd/export-contracts` + `contracts/api-v1/`: generador determinista y verificador (`--check`) del contrato autoritativo v1.
2. **Módulo Go y ejecutor de migraciones sin dependencias externas de CLI:**
   - Módulo: `github.com/odiseo0/magatzem-api` (alineado con `origin`).
   - Dado que no hay `goose`, `migrate` ni `psql` instalados en el entorno local, `cmd/migrate` ejecutará las migraciones embebidas (`migrations/*.sql` vía `embed.FS`) directamente con `pgx/v5` sobre `DATABASE_URL` registrando versiones en `magatzem.schema_migrations`.
3. **Tabla `refresh_tokens` alineada con `architecture.md` §7 y `api-v1.md` §2.1:**
   - `docs/architecture.md` y `docs/api-v1.md` especifican *refresh tokens* rotatorios revocables (`POST /v1/auth/refresh`), pero la tabla no figuraba aún en `docs/database-schema.md` §2.1. `T04` crea `magatzem.refresh_tokens` (`token_hash` SHA-256, `rotated_from_id`, `expires_at`, `revoked_at`) y actualiza `docs/database-schema.md` en la misma tarea para mantener la documentación sincronizada.
4. **Transaccionalidad, bloqueo determinista e idempotencia:**
   - Todo caso de uso de escritura abre **una sola transacción** (`db.WithTx`) en `application/`; los repositorios reciben `DBTX` y nunca llaman `Commit`/`Rollback`.
   - Orden determinista de `SELECT ... FOR UPDATE`: primero `stock_balances` ordenados por `(item_id ASC, location_id ASC)` (clave para transferencias concurrentes sin *deadlocks*) y luego `batches` ordenados por `(expires_at ASC, id ASC)` filtrando `status = 'active' AND qty_remaining > 0 AND expires_at >= <fecha_civil_local_workspace>`.
   - `GET /v1/sync/snapshot` se ejecuta en `db.WithRepeatableReadTx` (`IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly`).
   - Las futuras llamadas a Garage S3 (Fase 2) quedan explícitamente fuera de transacciones abiertas.
5. **Ajuste de índice `uq_mag_mov_op_sub` para salidas FEFO multi-lote:**
   - Una salida automática FEFO con un único `operation_id` puede consumir unidades de más de un lote del mismo `(item_id, location_id, movement_kind)`. Para permitir el desglose por lote manteniendo idempotencia por operación, `uq_mag_mov_op_sub` incluirá `COALESCE(batch_id, '00000000-0000-0000-0000-000000000000'::uuid)` y se documentará en `docs/database-schema.md` durante `T06`.
6. **Aislamiento multi-tenant y RBAC en vivo:**
   - Todas las tablas de dominio mantienen `UNIQUE (workspace_id, id)` y claves foráneas compuestas `(workspace_id, <fk_id>)`.
   - `WorkspaceRBAC` re-autoriza cada petición contra el estado actual de `workspace_members` o `integration_tokens.scopes` en PostgreSQL. Los cambios de permisos y tokens son *online-only* y exclusivos de `owner`.
   - El rol `magatzem_runtime` recibe únicamente `SELECT, INSERT` sobre `inventory_movements`; además un trigger `BEFORE UPDATE OR DELETE` bloquea toda mutación destructiva incluso si la conexión de desarrollo corre como dueño del esquema.
7. **Contratos y sincronización de archivos compartidos (propiedad e integración):**
   - Archivos compartidos que deben estabilizarse antes de cualquier trabajo paralelo:
     1. `migrations/0001..0003` (dueño de integración: `platform/db`).
     2. `internal/platform/{config,db,httputil}` (dueño de integración: `platform`).
     3. `cmd/api/main.go` (punto único de cableado HTTP; se modifica secuencialmente por vertical).
     4. `contracts/api-v1/*` (dueño de integración: `cmd/export-contracts`; `magatzem` solo consume copias fijadas).

## Dependency Order

```text
Phase 1A (Plataforma Go):
  T01 (go.mod + config) -> T02 (pgx/v5 + migrate) -> T03 (httputil + cmd/api) -> [C01]

Phase 1B (Migraciones PostgreSQL):
  T02 -> T04 (0001 identity/rbac/media) -> T05 (0002 catalog/stock/batches/ops) -> T06 (0003 kardex/sync/audit/grants) -> [C02]

Phase 1C (Auth + Workspaces RBAC):
  T03, T04 -> T07 (auth vertical) -> T08 (Auth middleware + integration_tokens) -> [C03]
  T06, T08 -> T09 (workspaces + audit use cases) -> T10 (workspaces HTTP + WorkspaceRBAC) -> [C04]

Phase 1D (Inventory: Catálogo + Kardex/FEFO):
  T01 -> T11 (inventory/domain puro + FEFO)   [puede avanzar tras T01; converge en T12]
  T10, T11 -> T12 (locations) -> T13 (suppliers) -> [C05]
  T12, T13 -> T14 (items + Multi-UOM) -> T15 (Kardex FOR UPDATE + FEFO) -> T16 (quarantine + tests -race) -> [C06]

Phase 1E (Sync + Exportador contracts/api-v1):
  T15 -> T17 (sync snapshot REPEATABLE READ + changes) -> T18 (sync/operations idempotente) -> [C07]
  T10, T16, T18 -> T19 (internal/contracts builders) -> T20 (cmd/export-contracts --check + contracts/api-v1/) -> [C08]
```

## Task List

### Phase 1A: Módulo Go y Base de Plataforma
- [x] T01: Inicializar módulo Go con configuración tipada por entorno
- [x] T02: Implementar pool transaccional `pgx/v5` con ejecutor de migraciones
- [x] T03: Implementar capa `httputil` con arranque base en `cmd/api`

### C01: Plataforma Go compilable y verificada
- [x] `go vet ./...`, `go build ./...` y pruebas unitarias de `config`, `db` y `httputil` pasan en verde
- [x] `GET /healthz` responde `200 OK` con `X-Request-Id` y apagado ordenado
- [x] Revisión y aprobación del usuario

### Phase 1B: Migraciones SQL de PostgreSQL (`DATABASE_URL`)
- [x] T04: Crear migración SQL `0001` para identidad, RBAC y medios
- [x] T05: Crear migración SQL `0002` para catálogo, saldos, lotes y operaciones
- [x] T06: Crear migración SQL `0003` para Kardex inmutable, sync, auditoría y permisos

### C02: Esquema PostgreSQL v1 completo y Kardex blindado
- [x] `cmd/migrate` aplica `0001`–`0004` de forma idempotente contra `DATABASE_URL`
- [x] Pruebas de integración verifican rechazo de UUID no-v7, rechazo de FK cruzada entre workspaces y bloqueo de `UPDATE`/`DELETE`/`TRUNCATE` sobre `inventory_movements`
- [x] Revisión y aprobación del usuario

### Phase 1C: Autenticación, Tokens de Integración y RBAC Multi-Tenant
- [x] T07: Implementar vertical `auth` como Resource Server OIDC (Authentik + JWKS + JIT)
- [x] T08: Implementar middleware `Auth` para JWT OIDC e `integration_tokens` SHA-256

### C03: Autenticación de usuarios e integraciones operativa
- [x] Pruebas de verificación JWT OIDC (RS256/ES256, rotación JWKS, `iss`/`aud`), aprovisionamiento JIT y `401 UNAUTHORIZED` pasan en verde
- [x] Los logs estructurados `slog` omiten secretos y tokens crudos
- [x] Revisión y aprobación del usuario

- [x] T09: Implementar casos de uso de `workspaces` con registro en `audit_events`
- [x] T10: Implementar endpoints de `workspaces` con middleware `WorkspaceRBAC`

### C04: Aislamiento multi-tenant y RBAC verificados
- [x] Pruebas negativas de acceso entre workspaces y permisos/scopes insuficientes devuelven `403 FORBIDDEN_PERMISSION`
- [x] Mutaciones *online-only* de permisos y tokens de integración exigen rol `owner` y auditan en `audit_events`
- [x] Revisión y aprobación del usuario

### Phase 1D: Vertical `inventory` (Catálogo, Kardex `FOR UPDATE` y FEFO)
- [x] T11: Implementar dominio puro de `inventory` con algoritmo FEFO
- [x] T12: Implementar vertical de ubicaciones en `inventory`
- [x] T13: Implementar vertical de proveedores en `inventory`

### C05: Dominio puro, ubicaciones y proveedores listos
- [x] `internal/inventory/domain` tiene cero imports de `net/http` y `pgx`
- [x] `locations` y `suppliers` validan `expectedVersion` (`409 VERSION_CONFLICT`) y emiten `sync_change_log`
- [x] Revisión y aprobación del usuario

- [x] T14: Implementar catálogo de artículos con conversiones Multi-UOM
- [x] T15: Implementar motor transaccional de Kardex con `FOR UPDATE`
- [x] T16: Implementar cuarentena de lotes con pruebas concurrentes `-race`

### C06: Motor de inventario, FEFO y concurrencia verificados
- [x] `go test -count=1 -v ./...` pasa en verde incluyendo ráfagas concurrentes de salidas/transferencias sin saldo negativo ni *deadlocks* (`CGO_ENABLED=0` sin `gcc`/`clang`/`cl` en este host Windows; `-race` requiere toolchain CGO)
- [x] FEFO automático descuenta por `expires_at ASC, id ASC` excluyendo lotes vencidos y en cuarentena
- [x] Revisión y aprobación del usuario

### Phase 1E: Núcleo `sync` y Exportador `contracts/api-v1/`
- [x] T17: Implementar lecturas de sincronización `snapshot` (`REPEATABLE READ`) / `changes`
- [x] T18: Implementar `POST /v1/sync/operations` con idempotencia en `sync_operation_receipts`

### C07: Motor de sincronización offline-first verificado
- [x] `GET /v1/sync/snapshot` corre en `REPEATABLE READ` devolviendo estado y `cursor` consistentes
- [x] Reintentos de `operationId` devuelven el recibo almacenado sin duplicar movimientos; conflictos de stock/versión devuelven recibo `conflict` sin abortar el lote
- [x] Revisión y aprobación del usuario

- [x] T19: Construir generadores deterministas de `contracts/api-v1/` en `internal/contracts`
- [x] T20: Implementar `cmd/export-contracts --check` para exportar `contracts/api-v1/`

### C08: Cierre de Fase 1 — Backend y contratos listos para `magatzem`
- [x] `go vet ./...`, `go build ./...`, `go test -count=1 -v ./...` y `go run ./cmd/export-contracts --check` pasan en verde (`CGO_ENABLED=0` sin `gcc`/`clang`/`cl` en este host Windows; `-race` requiere toolchain CGO)
- [x] `contracts/api-v1/` coincide exactamente con `docs/api-v1.md` y está listo para *vendoring* en `magatzem`
- [x] Revisión y aprobación final del usuario

## Risks and Mitigations

| Risk | Impact | Mitigation |
|---|---|---|
| `go` (`C:\Program Files\Go\bin\go.exe`) no está en el `PATH` por defecto de PowerShell 5.1 | Medium | Documentar el prefijo de `PATH` en los comandos de verificación y comprobar disponibilidad al inicio de `T01`. |
| El usuario de `DATABASE_URL` local podría carecer de privilegio `CREATEROLE` para crear `magatzem_runtime` | Medium | En `0001`/`0003`, crear el rol y asignar `GRANT`/`REVOKE` dentro de un bloque `DO $$ ... $$` idempotente que respete permisos existentes, garantizando siempre el trigger anti-`UPDATE`/`DELETE` sobre `inventory_movements` (que aplica incluso al dueño). |
| Índice `uq_mag_mov_op_sub` sin `batch_id` bloquearía salidas FEFO que consuman más de un lote bajo el mismo `operation_id` | High | Incluir `COALESCE(batch_id, '00000000-0000-0000-0000-000000000000'::uuid)` en `uq_mag_mov_op_sub` en `T06`, actualizar `docs/database-schema.md` y cubrirlo con prueba dedicada en `T15`. |
| *Deadlocks* bajo transferencias simultáneas entre dos ubicaciones (`A -> B` y `B -> A`) | High | Ordenar siempre los pares `(item_id, location_id)` de forma determinista antes de ejecutar `SELECT ... FOR UPDATE` y validar con prueba concurrente `-race` en `T16`. |
| Deriva entre rutas/códigos de error en Go y `contracts/api-v1/` consumido por `magatzem` | High | Centralizar códigos de error y catálogo de operaciones en `internal/contracts` y exigir `go run ./cmd/export-contracts --check` en `C08` y cada cambio futuro de contrato. |
| Base de datos de pruebas compartida con desarrollo en `DATABASE_URL` | Medium | Aislar pruebas de integración creando workspaces UUIDv7 únicos por test (o transacciones/limpieza acotada por `workspace_id`) y nunca ejecutar `DROP SCHEMA` destructivo sobre datos existentes. |

## Open Questions

1. **Ruta del módulo Go:** se propone `github.com/odiseo0/magatzem-api` (coincidente con el remoto `origin`). ¿Confirmas esta ruta o prefieres otro nombre de módulo?
2. **Bootstrap de usuario/workspace inicial:** `docs/api-v1.md` §2.1 expone `POST /v1/auth/login` y `POST /v1/auth/refresh`, pero no `POST /v1/auth/register`. En Fase 1 las pruebas sembrarán usuarios/workspaces directamente en PostgreSQL; ¿deseas que añadamos más adelante un subcomando CLI de seed local o mantener el alcance estricto del contrato v1?
3. **Ajuste de `uq_mag_mov_op_sub` y tabla `refresh_tokens` en `docs/database-schema.md`:** ¿apruebas incorporar `magatzem.refresh_tokens` en `T04` y añadir `COALESCE(batch_id, ...)` a `uq_mag_mov_op_sub` en `T06` para soportar salidas FEFO multi-lote bajo un mismo `operation_id`?
