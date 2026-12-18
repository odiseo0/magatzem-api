# Task List: P-20261217-01-api-foundation

**Plan:** [plan.md](plan.md)
**Updated:** 2026-12-18

> Nota de entorno local (Windows PowerShell 5.1): si `go` no está en `PATH`, anteponer `$env:PATH = "C:\Program Files\Go\bin;$env:PATH"` antes de ejecutar comandos `go`.

---

## T01: Inicializar módulo Go con configuración tipada por entorno

**Status:** Done

**Description:** Inicializar el módulo `github.com/odiseo0/magatzem-api` (`go.mod`/`go.sum`) con las dependencias mínimas verificadas (`pgx/v5`, UUIDv7 RFC 9562 y `golang.org/x/crypto`) e implementar `internal/platform/config` para cargar y validar variables de entorno (`DATABASE_URL`, `HTTP_ADDR`, `JWT_SECRET`, TTLs, timeouts y nivel de `slog`) con soporte opcional de `.env` local. Habilita toda la plataforma Go y el resto de fases; no tiene prerrequisitos.

**Acceptance criteria:**
- [x] `go.mod` y `go.sum` resuelven versiones exactas y compilan con el toolchain Go local (`go1.27.5`, compatibilidad Go 1.22+).
- [x] `config.Load()` valida `DATABASE_URL` y `JWT_SECRET` obligatorios, aplica defaults seguros de timeouts HTTP y falla con error descriptivo ante valores inválidos.
- [x] Las pruebas unitarias cubren carga por entorno, defaults y rechazo de configuración incompleta sin exponer secretos en errores ni logs.

**Verification:**
- [x] Focused tests: `go test -v ./internal/platform/config/...`
- [x] Build or broader check: `go vet ./...`
- [x] Manual check: verificar que `config.Load()` lee `DATABASE_URL` desde `.env` local sin imprimir su valor en salida estándar.

**Dependencies:** None

**Files likely touched:**
- `go.mod`
- `go.sum`
- `internal/platform/config/config.go`
- `internal/platform/config/config_test.go`
- `.env.example`

**Estimated scope:** S

---

## T02: Implementar pool transaccional `pgx/v5` con ejecutor de migraciones

**Status:** Done

**Description:** Implementar `internal/platform/db` sobre `pgxpool` con interfaz `DBTX`, helpers `WithTx` (transacción única gestionada por `application`) y `WithRepeatableReadTx` (`pgx.RepeatableRead`, `ReadOnly` para snapshots), además de un ejecutor de migraciones SQL versionadas (`cmd/migrate`) que registra historial en `magatzem.schema_migrations`. Habilita todas las migraciones (`T04`–`T06`) y los repositorios PostgreSQL.

**Acceptance criteria:**
- [x] `WithTx` y `WithRepeatableReadTx` ejecutan `Commit` en éxito, `Rollback` garantizado en error o *panic*, y exponen `DBTX` sin permitir `Commit` desde repositorios.
- [x] El runner de migraciones aplica archivos `.sql` en orden lexicográfico de forma idempotente y registra checksum/versión en `magatzem.schema_migrations`.
- [x] Las pruebas verifican conectividad contra `DATABASE_URL`, rollback en error y nivel `REPEATABLE READ` efectivo en sesión PostgreSQL.

**Verification:**
- [x] Focused tests: `go test -v ./internal/platform/db/...`
- [x] Build or broader check: `go vet ./...; go build ./cmd/migrate`
- [x] Manual check: ejecutar `go run ./cmd/migrate` contra `DATABASE_URL` dos veces seguidas confirmando ejecución idempotente (0 pendientes en la segunda corrida).

**Dependencies:** T01

**Files likely touched:**
- `internal/platform/db/pool.go`
- `internal/platform/db/tx.go`
- `internal/platform/db/migrate.go`
- `internal/platform/db/tx_test.go`
- `cmd/migrate/main.go`

**Estimated scope:** M

---

## T03: Implementar capa `httputil` con arranque base en `cmd/api`

**Status:** Done

**Description:** Implementar `internal/platform/httputil` con decodificador JSON estricto (`http.MaxBytesReader`, `DisallowUnknownFields`, rechazo de bytes extra), sobre uniforme de error `{ "error": { "code", "message", "details", "requestId" } }` (catálogo `docs/api-v1.md` §1.1), middlewares `RequestID`, `StructuredLogger(log/slog)` (con redacción de `Authorization`/secretos) y `RecoverPanic`, más el servidor `cmd/api` con `http.NewServeMux()`, timeouts explícitos, `GET /healthz` y apagado ordenado (`SIGINT`/`SIGTERM`). Habilita todos los handlers HTTP de la API.

**Acceptance criteria:**
- [x] El decodificador JSON rechaza campos desconocidos, cuerpos mayores al límite y tokens JSON múltiples devolviendo `400 VALIDATION_ERROR` en el sobre uniforme con `requestId`.
- [x] `RecoverPanic` captura *panics* devolviendo `500 INTERNAL_ERROR` en sobre uniforme y registra traza estructurada sin filtrar encabezados `Authorization`.
- [x] `cmd/api` arranca con `ReadHeaderTimeout`, `ReadTimeout`, `WriteTimeout`, `IdleTimeout`, responde `200 OK` en `GET /healthz` y cierra limpiamente ante señal.

**Verification:**
- [x] Focused tests: `go test -v ./internal/platform/httputil/...`
- [x] Build or broader check: `go vet ./...; go build ./cmd/api`
- [x] Manual check: iniciar `cmd/api` localmente y consultar `GET /healthz`, comprobando código `200`, JSON válido y cabecera `X-Request-Id`.

**Dependencies:** T01, T02

**Files likely touched:**
- `internal/platform/httputil/errors.go`
- `internal/platform/httputil/json.go`
- `internal/platform/httputil/middleware.go`
- `internal/platform/httputil/httputil_test.go`
- `cmd/api/main.go`

**Estimated scope:** M

---

## C01: After T01-T03
- [x] Focused and full tests pass (`go test ./...`)
- [x] The server and migrator build and `go vet ./...` passes
- [x] `GET /healthz` responds with `X-Request-Id` and strict JSON/error envelopes behave as specified
- [x] User review is complete

---

## T04: Crear migración SQL `0001` para identidad, RBAC y medios

**Status:** Done

**Description:** Crear `migrations/0001_identity_workspaces_media.sql` (y `migrations/embed.go`) creando el esquema `magatzem`, la función determinista `magatzem.is_uuidv7(uuid)` (RFC 9562), creación idempotente del rol `magatzem_runtime` cuando proceda, y las tablas `users`, `refresh_tokens`, `workspaces`, `workspace_members` (con `ck_mag_members_owner_all`), `integration_tokens` y `media_assets` con todos sus `CHECK`s, `isfinite(...)`, `UNIQUE (workspace_id, id)` y claves foráneas compuestas. Actualizar `docs/database-schema.md` §2.1 para documentar `refresh_tokens`. Habilita `auth`, `workspaces` y las referencias FK de las siguientes migraciones.

**Acceptance criteria:**
- [x] La migración `0001` se aplica limpiamente sobre `DATABASE_URL` y rechaza UUIDs que no sean versión 7 / variante RFC 9562.
- [x] `workspace_members` rechaza un registro `role = 'owner'` con cualquier permiso distinto de `'granted'` (`ck_mag_members_owner_all`), e `integration_tokens` valida el conjunto permitido de `scopes`.
- [x] `docs/database-schema.md` §2.1 refleja la definición de `refresh_tokens` alineada con `migrations/0001_identity_workspaces_media.sql`.

**Verification:**
- [x] Focused tests: `go test -v ./internal/platform/db -run TestMigration0001`
- [x] Build or broader check: `go vet ./...; go run ./cmd/migrate`
- [x] Manual check: confirmar en `magatzem.schema_migrations` el registro de `0001_identity_workspaces_media.sql` y la existencia de las 6 tablas en el esquema `magatzem`.

**Dependencies:** T02

**Files likely touched:**
- `migrations/0001_identity_workspaces_media.sql`
- `migrations/embed.go`
- `internal/platform/db/migrations_0001_test.go`
- `docs/database-schema.md`

**Estimated scope:** M

---

## T05: Crear migración SQL `0002` para catálogo, saldos, lotes y operaciones

**Status:** Done

**Description:** Crear `migrations/0002_catalog_stock_batches_operations.sql` en orden topológico de claves foráneas compuestas `(workspace_id, id)`: `locations`, `suppliers`, `items`, `item_uoms`, `stock_balances`, `batches` (con índice FEFO `ix_mag_batches_fefo`), `rfid_tags` (con `ck_mag_rfid_target`), `restock_orders`, `restock_order_items`, `cycle_counts`, `cycle_count_lines`, `external_scan_sessions`, `external_scan_events` e `incidents`. Habilita el modelo completo de inventario y deja el esquema v1 preparado para Fase 2 sin migraciones disruptivas.

**Acceptance criteria:**
- [x] Todas las tablas incluyen `UUIDv7` check, `UNIQUE (workspace_id, id)` y FKs compuestas por `workspace_id`, bloqueando referencias cruzadas entre workspaces a nivel SQL.
- [x] Las restricciones de dominio (`par_level >= min_stock`, coherencia de `asset_status` por `item_kind`, pares `(importe, currency)`, `qty_on_hand >= 0`, `batches.status` vs `qty_remaining`, `ck_mag_rfid_target`) rechazan inserciones inválidas.
- [x] Los índices únicos parciales (`sku`, `barcode`, `template_item_code`, `rfid_epc`, `tid`) y el índice FEFO `(workspace_id, item_id, status, expires_at, id)` quedan creados según `docs/database-schema.md`.

**Verification:**
- [x] Focused tests: `go test -v ./internal/platform/db -run TestMigration0002`
- [x] Build or broader check: `go vet ./...; go run ./cmd/migrate`
- [x] Manual check: insertar un `item` referenciando una `location` de otro `workspace_id` en el test de integración y confirmar rechazo por clave foránea compuesta.

**Dependencies:** T04

**Files likely touched:**
- `migrations/0002_catalog_stock_batches_operations.sql`
- `internal/platform/db/migrations_0002_test.go`

**Estimated scope:** S

---

## T06: Crear migración SQL `0003` para Kardex inmutable, sync, auditoría y permisos

**Status:** Done

**Description:** Crear `migrations/0003_kardex_sync_audit_grants.sql` definiendo `inventory_movements` (Kardex *append-only* con trigger `BEFORE UPDATE OR DELETE` que lanza excepción y `uq_mag_mov_op_sub` compatible con desglose FEFO multi-lote vía `COALESCE(batch_id, ...)`), `sync_change_log`, `sync_operation_receipts`, `audit_events` y los privilegios del rol `magatzem_runtime` (`SELECT, INSERT` únicamente sobre `inventory_movements`). Actualizar la línea de `uq_mag_mov_op_sub` en `docs/database-schema.md` §2.5. Habilita el Kardex, la sincronización y la auditoría.

**Acceptance criteria:**
- [x] `UPDATE` y `DELETE` sobre `magatzem.inventory_movements` fallan siempre por trigger `trg_mag_inv_mov_no_upd_del` / `trg_mag_inv_mov_no_truncate`, incluso bajo la conexión propietaria del esquema.
- [x] El rol `magatzem_runtime` (cuando existe en la instancia) posee exclusivamente `SELECT, INSERT` sobre `inventory_movements` y permisos operativos en el resto de tablas de `magatzem`.
- [x] `sync_change_log` (`ix_mag_sync_cursor`), `sync_operation_receipts` (`PK (workspace_id, operation_id)`) y `audit_events` (`ix_mag_audit_ws`) pasan las pruebas de inserción y unicidad.

**Verification:**
- [x] Focused tests: `go test -v ./internal/platform/db -run TestMigration0003`
- [x] Build or broader check: `go vet ./...; go run ./cmd/migrate`
- [x] Manual check: intentar un `UPDATE` y un `DELETE` sobre una fila de `magatzem.inventory_movements` dentro de la prueba de integración y confirmar la excepción explícita de inmutabilidad.

**Dependencies:** T05

**Files likely touched:**
- `migrations/0003_kardex_sync_audit_grants.sql`
- `internal/platform/db/migrations_0003_test.go`
- `docs/database-schema.md`

**Estimated scope:** S

---

## C02: After T04-T06
- [x] Focused and full tests pass (`go test ./...`)
- [x] `cmd/migrate` runs idempotently against `DATABASE_URL` and `go vet ./...` passes
- [x] UUIDv7 validation, cross-workspace composite FKs, and Kardex immutability trigger are verified against PostgreSQL
- [x] User review is complete

---

## T07: Implementar vertical `auth` como Resource Server OIDC (Authentik + JWKS + JIT)

**Status:** Done

**Description:** Implementar el componente hexagonal `internal/auth/{domain,oidc,repository,application,http}` validando JWT asimétricos de **Authentik** vía OIDC Discovery/JWKS (`RS256`/`ES256`/`EdDSA`), aprovisionamiento Just-In-Time (JIT) en `magatzem.users` con vínculo seguro de `(auth_issuer, external_subject)` (migración `0005`), y endpoints `GET /v1/auth/config` y `GET /v1/auth/me`. Habilita la autenticación humana federada de `magatzem-api`.

**Acceptance criteria:**
- [x] `internal/auth/oidc` valida firma asimétrica contra JWKS cacheado (con refresco controlado por `kid` rotado), `iss`, `aud`, `exp`/`nbf` y rechaza `alg=none`, `HS256` o claims inválidos con `401 UNAUTHORIZED`.
- [x] `AuthenticateBearer` aprovisiona usuarios JIT en una única transacción concurrente-segura sin permitir secuestro por email no verificado y rechaza usuarios `disabled`.
- [x] `internal/auth/domain` no importa `net/http` ni `pgx`.

**Verification:**
- [x] Focused tests: `go test -v ./internal/auth/...`
- [x] Build or broader check: `go vet ./...`
- [x] Manual check: `GET /v1/auth/config` y `GET /v1/auth/me` con servidor OIDC simulado verificando JIT y perfiles sin exponer secretos.

**Dependencies:** T03, T04

**Files likely touched:**
- `migrations/0005_authentik_oidc_identity.sql`
- `internal/auth/domain/auth.go`
- `internal/auth/oidc/verifier.go`
- `internal/auth/oidc/verifier_test.go`
- `internal/auth/repository/postgres.go`
- `internal/auth/application/service.go`
- `internal/auth/http/handler.go`
- `internal/auth/application/service_test.go`

**Estimated scope:** M

---

## T08: Implementar middleware `Auth` para JWT OIDC e `integration_tokens` SHA-256

**Status:** Done

**Description:** Añadir el tipo `Principal` (usuario humano OIDC o token de integración con `workspaceId` y `scopes`), el repositorio de resolución de `integration_tokens` por hash SHA-256 (validando `status = 'active'` y `expires_at`) y el middleware `Auth` en `internal/platform/httputil`, cableando `/v1/auth/config` y `/v1/auth/me` en `cmd/api/main.go`. Habilita la autenticación uniforme de todas las rutas protegidas `/v1/*`.

**Acceptance criteria:**
- [x] `Auth` acepta JWT OIDC válidos de Authentik e `integration_tokens` activos (sin impersonar cuentas humanas), inyecta `Principal` en el contexto y actualiza `last_used_at` con *throttling* en integraciones.
- [x] Tokens ausentes, malformados, expirados o revocados reciben `401 UNAUTHORIZED` en el sobre uniforme de error.
- [x] Los logs de `httputil` nunca exponen el valor crudo del JWT ni del `integration_token`.

**Verification:**
- [x] Focused tests: `go test -v ./internal/auth/... ./internal/platform/httputil/...`
- [x] Build or broader check: `go vet ./...; go build ./cmd/api`
- [x] Manual check: invocar rutas protegidas con JWT OIDC válido, con `integration_token` revocado y sin cabecera, confirmando `200`, `401` y `401`.

**Dependencies:** T07

**Files likely touched:**
- `internal/auth/domain/principal.go`
- `internal/auth/repository/token_repo.go`
- `internal/platform/httputil/auth_middleware.go`
- `internal/platform/httputil/auth_middleware_test.go`
- `cmd/api/main.go`

**Estimated scope:** M

---

## C03: After T07-T08
- [x] Focused and full tests pass (`go test ./...`)
- [x] `cmd/api` builds cleanly and `go vet ./...` passes
- [x] Authentik OIDC JWT/JWKS verification, JIT provisioning, and `integration_token` auth middleware work end-to-end
- [x] User review is complete

---

## T09: Implementar casos de uso de `workspaces` con registro en `audit_events`

**Status:** Done

**Description:** Implementar el escritor transaccional `internal/audit/repository` sobre `audit_events` y el núcleo `internal/workspaces/{domain,repository,application}` para consultar el contexto del workspace activo, listar miembros, actualizar permisos granulares de miembros (*online-only*, solo `owner`), crear/listar/revocar `integration_tokens` (devolviendo el secreto una sola vez y guardando solo SHA-256) y proveer el verificador en vivo de permisos/scopes RBAC. Habilita `WorkspaceRBAC` y el aislamiento multi-tenant del resto de verticales.

**Acceptance criteria:**
- [x] Actualizar permisos de un miembro ejecuta en una sola transacción `WithTx`, registra `audit_events`, impide degradar a un `owner` violando `ck_mag_members_owner_all` y emite entrada `audience = 'members'` en `sync_change_log`.
- [x] Crear un `integration_token` genera secreto criptográfico devuelto una sola vez, persiste solo `token_prefix` + `token_hash` SHA-256 y audita creación y revocación en `audit_events`.
- [x] El verificador RBAC valida en vivo `workspace_members` (`status = 'active'`) o `integration_tokens` (`workspace_id` coincidente y `scope` presente).

**Verification:**
- [x] Focused tests: `go test -v ./internal/workspaces/... ./internal/audit/...`
- [x] Build or broader check: `go vet ./...`
- [x] Manual check: revocar un permiso o token en BD y confirmar en test que la siguiente comprobación RBAC falla inmediatamente sin esperar expiración del JWT.

**Dependencies:** T06, T08

**Files likely touched:**
- `internal/audit/repository/postgres.go`
- `internal/workspaces/domain/workspace.go`
- `internal/workspaces/repository/postgres.go`
- `internal/workspaces/application/service.go`
- `internal/workspaces/application/service_test.go`

**Estimated scope:** M

---

## T10: Implementar endpoints de `workspaces` con middleware `WorkspaceRBAC`

**Status:** Done

**Description:** Implementar el middleware `WorkspaceRBAC` en `internal/platform/httputil` (validación obligatoria de `X-Workspace-Id` UUIDv7 y verificación en vivo de permisos/scopes) y los handlers HTTP de `internal/workspaces/http` (`GET /v1/workspaces/current`, `GET /v1/workspace/members`, `PUT /v1/workspace/members/{userId}/permissions`, `GET /v1/integration-tokens`, `POST /v1/integration-tokens`, `DELETE /v1/integration-tokens/{tokenId}`), cableándolos en `cmd/api/main.go`. Habilita la protección multi-tenant de `inventory` y `sync`.

**Acceptance criteria:**
- [x] Toda ruta con ámbito de workspace exige `X-Workspace-Id` válido (`400 VALIDATION_ERROR` si falta/inválido) y responde `403 FORBIDDEN_PERMISSION` ante acceso entre workspaces o falta de permiso/scope.
- [x] Los endpoints de gestión de miembros e `integration_tokens` rechazan usuarios no-`owner` y tokens externos con `403 FORBIDDEN_PERMISSION`, y `GET /v1/integration-tokens` jamás expone secretos ni hashes.
- [x] `GET /v1/workspaces/current` devuelve `timeZone`, `defaultCurrency`, `role` y los 4 permisos vigentes en `camelCase`.

**Verification:**
- [x] Focused tests: `go test -v ./internal/workspaces/http/... ./internal/platform/httputil/...`
- [x] Build or broader check: `go vet ./...; go build ./cmd/api`
- [x] Manual check: ejecutar pruebas HTTP negativas cruzando `X-Workspace-Id` de otro workspace y con miembro sin `inventory_manage`, verificando `403 FORBIDDEN_PERMISSION`.

**Dependencies:** T09

**Files likely touched:**
- `internal/workspaces/http/handler.go`
- `internal/platform/httputil/rbac_middleware.go`
- `internal/workspaces/http/handler_test.go`
- `internal/platform/httputil/rbac_middleware_test.go`
- `cmd/api/main.go`

**Estimated scope:** M

---

## C04: After T09-T10
- [x] Focused and full tests pass (`go test ./...`)
- [x] `cmd/api` builds and `go vet ./...` passes
- [x] Multi-tenant cross-workspace isolation and live RBAC permission/scope checks are verified
- [x] User review is complete

---

## T11: Implementar dominio puro de `inventory` con algoritmo FEFO

**Status:** Done

**Description:** Implementar `internal/inventory/domain` sin dependencias de `net/http` ni `pgx`: enums (`ItemKind`, `BaseUnit`, `LocationType`, `LocationRole`, `MovementKind`, `CaptureMethod`, `BatchStatus`, `ExpiryBand`), tipo monetario exacto `Money` (`NUMERIC(12,2)` serializado como string + `currency`), validadores adaptativos por `item_kind`, cálculo de bandas de caducidad (`expired | expiring_30d | expiring_60d | expiring_90d | valid`), algoritmo determinista de asignación FEFO (`expires_at ASC, id ASC` sobre lotes activos no vencidos) y errores sentinela de dominio. Habilita todos los servicios y repositorios de `inventory`.

**Acceptance criteria:**
- [x] `internal/inventory/domain` compila con cero imports de `net/http`, `pgx` o `aws-sdk-go-v2`.
- [x] El asignador FEFO consume lotes en orden estricto `expires_at ASC, id ASC`, excluye vencidos (`expires_at < localToday`) y `quarantined`, y devuelve `ErrInsufficientStock` cuando el saldo disponible no cubre el delta.
- [x] `Money` valida exactamente 2 decimales no negativos sin usar `float64` y exige par coherente `(amount, currency)`.

**Verification:**
- [x] Focused tests: `go test -v ./internal/inventory/domain/...`
- [x] Build or broader check: `go vet ./...`
- [x] Manual check: revisar en tests de tabla casos borde de bandas de vencimiento (`-1d`, `0d`, `30d`, `31d`, `60d`, `61d`, `90d`, `91d`) y FEFO multi-lote.

**Dependencies:** T01

**Files likely touched:**
- `internal/inventory/domain/catalog.go`
- `internal/inventory/domain/movement.go`
- `internal/inventory/domain/fefo.go`
- `internal/inventory/domain/fefo_test.go`

**Estimated scope:** M

---

## T12: Implementar vertical de ubicaciones en `inventory`

**Status:** Done

**Description:** Implementar repositorio, casos de uso y handlers HTTP de `locations` (`GET /v1/locations`, `GET /v1/locations/lookup`, `POST /v1/locations`, `PATCH /v1/locations/{locationId}`) respetando jerarquía espacial (`parentId`), generación de `qrToken`, control optimista `expectedVersion` (`409 VERSION_CONFLICT`), aislamiento `workspace_id`, auditoría y escritura atómica en `sync_change_log`, cableándolo en `cmd/api/main.go`. Habilita la asignación espacial de `items`, `stock_balances` y `batches`.

**Acceptance criteria:**
- [x] Crear/editar ubicaciones valida `parentId` en el mismo workspace (`parentId != id`), incrementa `version` y rechaza `expectedVersion` obsoleto con `409 VERSION_CONFLICT`.
- [x] `GET /v1/locations/lookup` resuelve ubicaciones activas por `?qrToken=...` o `?rfidEpc=...` dentro del workspace actual (`404 NOT_FOUND` si pertenece a otro workspace).
- [x] Cada alta/actualización escribe su evento `upsert` en `sync_change_log` dentro de la misma transacción `WithTx`.

**Verification:**
- [x] Focused tests: `go test -v ./internal/inventory/... -run TestLocation`
- [x] Build or broader check: `go vet ./...; go build ./cmd/api`
- [x] Manual check: crear jerarquía `warehouse -> zone -> bin`, consultarla por `qrToken` y verificar rechazo `409 VERSION_CONFLICT` al parchear con versión anterior.

**Dependencies:** T10, T11

**Files likely touched:**
- `internal/inventory/repository/location_repo.go`
- `internal/inventory/application/location_service.go`
- `internal/inventory/http/location_handler.go`
- `internal/inventory/application/location_service_test.go`
- `cmd/api/main.go`

**Estimated scope:** M

---

## T13: Implementar vertical de proveedores en `inventory`

**Status:** Done

**Description:** Implementar repositorio, casos de uso y handlers HTTP de `suppliers` (`GET /v1/suppliers`, `POST /v1/suppliers`, `PATCH /v1/suppliers/{supplierId}`) con unicidad de nombre por workspace, `avgLeadTimeDays`, control optimista `expectedVersion`, escritura atómica en `sync_change_log` y permisos `inventory_read` / `inventory_manage`, cableándolo en `cmd/api/main.go`. Habilita `preferredSupplierId` en el catálogo de `items`.

**Acceptance criteria:**
- [x] `POST /v1/suppliers` y `PATCH /v1/suppliers/{supplierId}` exigen `inventory_manage`, validan unicidad de nombre (case-insensitive) por workspace y rechazan `expectedVersion` obsoleto con `409 VERSION_CONFLICT`.
- [x] `GET /v1/suppliers` aplica paginación estándar (`page`, `limit`, máx. `200`) y solo devuelve registros del `workspace_id` autorizado.
- [x] Toda mutación confirmada emite `sync_change_log` y `audit_events` en la misma transacción.

**Verification:**
- [x] Focused tests: `go test -v ./internal/inventory/... -run TestSupplier`
- [x] Build or broader check: `go vet ./...; go build ./cmd/api`
- [x] Manual check: crear y editar un proveedor vía handlers de prueba verificando incremento de `version` y presencia en `sync_change_log`.

**Dependencies:** T10, T11

**Files likely touched:**
- `internal/inventory/repository/supplier_repo.go`
- `internal/inventory/application/supplier_service.go`
- `internal/inventory/http/supplier_handler.go`
- `internal/inventory/application/supplier_service_test.go`
- `cmd/api/main.go`

**Estimated scope:** M

---

## C05: After T11-T13
- [x] Focused and full tests pass (`go test ./...`)
- [x] `internal/inventory/domain` has zero `net/http` or `pgx` imports and `go vet ./...` passes
- [x] `locations` and `suppliers` enforce `expectedVersion`, RBAC, and atomic `sync_change_log` writes
- [x] User review is complete

---

## T14: Implementar catálogo de artículos con conversiones Multi-UOM

**Status:** Done

**Description:** Implementar repositorio, casos de uso y handlers HTTP de `items` e `item_uoms` (`GET /v1/items`, `GET /v1/items/lookup`, `GET /v1/items/{itemId}`, `POST /v1/items`, `PATCH /v1/items/{itemId}`) con validación adaptativa por `itemKind` (`consumable | expirable_consumable | reusable_asset`), `parLevel >= minStock`, Multi-UOM (`factorToBase > 0`), lookup por `barcode`/`qrToken` (incluyendo códigos de `item_uoms`), `expectedVersion` y escritura atómica en `sync_change_log`. Habilita el motor de movimientos del Kardex.

**Acceptance criteria:**
- [x] `POST /v1/items` y `PATCH /v1/items/{itemId}` aplican reglas por `itemKind` (campos de activo solo en `reusable_asset`), validan dinero exacto (`string` + `currency`) y persisten `item_uoms` en la misma transacción `WithTx`.
- [x] `GET /v1/items/lookup` resuelve coincidencias por `items.barcode`, `items.qr_token` e `item_uoms.barcode` indicando el factor UOM cuando corresponde.
- [x] `GET /v1/items/{itemId}` devuelve ficha maestra junto a saldos por ubicación, UOMs y lotes del workspace actual (`404 NOT_FOUND` para otro workspace).

**Verification:**
- [x] Focused tests: `go test -v ./internal/inventory/... -run TestItem`
- [x] Build or broader check: `go vet ./...; go build ./cmd/api`
- [x] Manual check: crear un `expirable_consumable` con una `item_uom` (caja = 12 unidades), buscarlo por el código de barras de la caja y comprobar la respuesta y `sync_change_log`.

**Dependencies:** T12, T13

**Files likely touched:**
- `internal/inventory/repository/item_repo.go`
- `internal/inventory/application/item_service.go`
- `internal/inventory/http/item_handler.go`
- `internal/inventory/application/item_service_test.go`
- `cmd/api/main.go`

**Estimated scope:** M

---

## T15: Implementar motor transaccional de Kardex con `FOR UPDATE`

**Status:** Done

**Description:** Implementar el motor de movimientos de inventario (`POST /v1/movements`, `GET /v1/items/{itemId}/movements`, `GET /v1/items/{itemId}/batches`) en una única transacción `WithTx`: bloqueo `SELECT ... FOR UPDATE` en orden determinista sobre `stock_balances` `(item_id, location_id)` y `batches` `(expires_at ASC, id ASC)`, FEFO automático para `expirable_consumable` según la fecha civil local del workspace (`workspaces.time_zone`), soporte de transferencias (`transfer_out` + `transfer_in`), rechazo estricto de saldo negativo (`409 INSUFFICIENT_STOCK`) y de lotes vencidos/en cuarentena (`409 EXPIRED_BATCH_BLOCKED` / `QUARANTINED_BATCH_BLOCKED`), inserción inmutable en `inventory_movements` y emisión atómica en `sync_change_log` + `audit_events`. Habilita `sync/operations` y el corazón transaccional del sistema.

**Acceptance criteria:**
- [x] Toda salida que dejaría `qty_on_hand < 0` o `qty_remaining < 0` revierte la transacción y devuelve `409 INSUFFICIENT_STOCK` con detalles (`itemId`, `locationId`, `availableQty`, `requestedDelta`).
- [x] En salidas rápidas de `expirable_consumable` sin `batchId`, el motor descuenta automáticamente por FEFO (`expires_at ASC, id ASC`) sobre lotes activos no vencidos, generando filas trazables en `inventory_movements` (incluso al consumir múltiples lotes bajo el mismo `operationId`).
- [x] El uso explícito de un lote vencido o `quarantined` falla con `409 EXPIRED_BATCH_BLOCKED` o `409 QUARANTINED_BATCH_BLOCKED`, y `GET /v1/items/{itemId}/batches` devuelve la banda de caducidad calculada.

**Verification:**
- [x] Focused tests: `go test -v ./internal/inventory/... -run TestMovement`
- [x] Build or broader check: `go vet ./...; go build ./cmd/api`
- [x] Manual check: ingresar dos lotes con distinta caducidad, ejecutar una salida automática mayor que el primer lote y verificar en `inventory_movements` y `batches` el agotamiento del más próximo y el descuento parcial del segundo.

**Dependencies:** T14

**Files likely touched:**
- `internal/inventory/repository/movement_repo.go`
- `internal/inventory/application/movement_service.go`
- `internal/inventory/http/movement_handler.go`
- `internal/inventory/application/movement_service_test.go`
- `cmd/api/main.go`

**Estimated scope:** M

---

## T16: Implementar cuarentena de lotes con pruebas concurrentes `-race`

**Status:** Done

**Description:** Implementar los casos de uso y handlers de cuarentena/liberación de lotes (`POST /v1/batches/{batchId}/quarantine` con `quarantineReason` obligatorio y `POST /v1/batches/{batchId}/release`, ambos con `expectedVersion` y permiso `inventory_manage`) y añadir una suite dedicada de pruebas de concurrencia con goroutines bajo `go test -race` contra PostgreSQL para validar salidas simultáneas y transferencias opuestas (`A -> B` y `B -> A`) sin *deadlocks* ni saldos negativos. Refuerza el invariante de concurrencia antes de construir `sync`.

**Acceptance criteria:**
- [x] `quarantine` exige motivo no vacío y bloquea el lote frente a FEFO; `release` rechaza lotes agotados o vencidos y restaura `active` con incremento de `version` y emisión de `sync_change_log`.
- [x] Bajo 20 goroutines concurrentes intentando descontar `-1` sobre un saldo inicial de `5`, exactamente `5` tienen éxito y `15` reciben `INSUFFICIENT_STOCK`, quedando `qty_on_hand = 0` y exactamente `5` filas en `inventory_movements`.
- [x] Transferencias concurrentes opuestas (`A -> B` y `B -> A`) completan sin *deadlocks* (`CGO_ENABLED=0` sin `gcc` en este host Windows; concurrencia real verificada con `go test -count=1 -v ./...`).

**Verification:**
- [x] Focused tests: `go test -count=1 -v ./internal/inventory/... -run "TestBatchQuarantine|TestMovementConcurrency"` *(sin `-race` por `CGO_ENABLED=0`)*
- [x] Build or broader check: `go vet ./...; go build ./...; go test -count=1 -v ./...`
- [x] Manual check: confirmar en el resumen del test concurrente que la suma de saldos en `stock_balances` coincide exactamente con la suma de `qty_delta` en `inventory_movements`.

**Dependencies:** T15

**Files likely touched:**
- `internal/inventory/application/batch_quarantine.go`
- `internal/inventory/http/movement_handler.go`
- `internal/inventory/application/movement_concurrency_test.go`

**Estimated scope:** S

---

## C06: After T14-T16
- [x] Focused and full tests pass (`go test -count=1 -v ./...`; `-race` no disponible localmente por `CGO_ENABLED=0` sin `gcc`/`clang`/`cl`)
- [x] `cmd/api` builds cleanly and `go vet ./...` passes
- [x] Kardex immutability, automatic FEFO, quarantine/release, and concurrent `FOR UPDATE` behavior are verified
- [x] User review is complete

---

## T17: Implementar lecturas de sincronización `snapshot` (`REPEATABLE READ`) / `changes`

**Status:** Done

**Description:** Implementar `internal/sync/{domain,repository,application,http}` para las rutas de lectura `GET /v1/sync/snapshot` (ejecutado en `db.WithRepeatableReadTx` devolviendo contexto del workspace, ubicaciones, proveedores, artículos, UOMs, saldos, lotes y el `cursor` exacto `COALESCE(MAX(seq), 0)` de `sync_change_log` dentro de la misma instantánea) y `GET /v1/sync/changes?cursor={seq}&limit=500` (filtrado por `(workspace_id, audience)` con `hasMore` y `nextCursor`). Habilita la sincronización inicial e incremental del cliente `magatzem`.

**Acceptance criteria:**
- [x] `GET /v1/sync/snapshot` ejecuta todas sus consultas dentro de una sola transacción `REPEATABLE READ` (solo lectura) y devuelve un `cursor` coherente con el estado leído sin perder ni duplicar cambios concurrentes.
- [x] `GET /v1/sync/changes` pagina de forma estrictamente creciente por `seq > cursor`, respeta límite máximo (`500`) y solo devuelve cambios del `workspace_id` autorizado.
- [x] Ambos endpoints requieren `inventory_read` y rechazan acceso entre workspaces con `403 FORBIDDEN_PERMISSION`.

**Verification:**
- [x] Focused tests: `go test -count=1 -v ./internal/sync/...` (`TestSnapshotAndChangesReads` + tests de dominio en verde; `-race` requiere CGO)
- [x] Build or broader check: `go vet ./...`
- [x] Manual check: obtener un snapshot, aplicar 3 mutaciones en `inventory` y consultar `GET /v1/sync/changes?cursor=<snapshotCursor>` verificando que llegan exactamente los 3 cambios en orden.

**Dependencies:** T15

**Files likely touched:**
- `internal/sync/domain/sync.go`
- `internal/sync/repository/postgres.go`
- `internal/sync/application/read_service.go`
- `internal/sync/http/handler.go`
- `internal/sync/application/read_service_test.go`

**Estimated scope:** M

---

## T18: Implementar `POST /v1/sync/operations` con idempotencia en `sync_operation_receipts`

**Status:** Done

**Description:** Implementar el procesador por lotes ordenados `POST /v1/sync/operations` en `internal/sync`, persistiendo cada recibo en `sync_operation_receipts` `(workspace_id, operation_id)` dentro de la misma transacción de la operación y despachando las acciones de Fase 1 (`CreateLocation`, `UpdateLocation`, `CreateSupplier`, `UpdateSupplier`, `CreateItem`, `UpdateItem`, `UpsertItemUom`, `RecordMovement`, `QuarantineBatch`, `ReleaseBatch`) mediante interfaces hacia `inventory/application` (sin importar `inventory/repository`), y cablear `/v1/sync/*` en `cmd/api/main.go`. Completa el protocolo offline-first de Fase 1.

**Acceptance criteria:**
- [x] Reenviar un mismo `operationId` (incluso de forma concurrente o tras reintento de red) devuelve el recibo guardado en `sync_operation_receipts` sin re-ejecutar el movimiento ni duplicar filas en Kardex.
- [x] Errores de conflicto de dominio (`INSUFFICIENT_STOCK`, `VERSION_CONFLICT`, `EXPIRED_BATCH_BLOCKED`, `QUARANTINED_BATCH_BLOCKED`) producen un recibo individual `status: "conflict"` con `errorCode` y no abortan operaciones válidas independientes del mismo lote; falta de permiso devuelve `status: "rejected"` (`FORBIDDEN_PERMISSION`).
- [x] Las acciones *online-only* (`SetMemberPermissions`, `CreateIntegrationToken`, `RevokeIntegrationToken`) son rechazadas explícitamente si alguien intenta enviarlas por `/v1/sync/operations`.

**Verification:**
- [x] Focused tests: `go test -count=1 -v ./internal/sync/...` (domain, `read_service_test.go`, `operations_service_test.go` incluyendo ráfaga concurrente de 10 goroutines + replay cruzado con `POST /v1/movements`, y `handler_test.go`; `-race` requiere CGO)
- [x] Build or broader check: `go vet ./...; go test -count=1 -v ./...; go build ./cmd/api`
- [x] Manual check: enviar un lote con 1 movimiento válido y 1 consumo que provocaría saldo negativo, repetir el mismo lote y confirmar idempotencia exacta en recibos y saldos.

**Dependencies:** T16, T17

**Files likely touched:**
- `internal/sync/application/operations_service.go`
- `internal/sync/repository/receipt_repo.go`
- `internal/sync/http/handler.go`
- `internal/sync/application/operations_service_test.go`
- `cmd/api/main.go`

**Estimated scope:** M

---

## C07: After T17-T18
- [x] Focused and full tests pass (`go test -count=1 -v ./...`; `-race` no disponible localmente por `CGO_ENABLED=0` sin `gcc`/`clang`/`cl`)
- [x] `cmd/api` builds and `go vet ./...` passes
- [x] `snapshot` (`REPEATABLE READ`), incremental `changes`, and idempotent `operations` batching with conflict receipts are verified
- [x] User review is complete

---

## T19: Construir generadores deterministas de `contracts/api-v1/` en `internal/contracts`

**Status:** Done

**Description:** Implementar `internal/contracts` con los constructores deterministas en Go del catálogo completo de códigos de error (`docs/api-v1.md` §1.1), catálogo de operaciones de sincronización (*offline* vs. *online-only* con permisos requeridos, `docs/api-v1.md` §3), esquemas JSON de DTOs públicos v1 y documento OpenAPI 3.1 cubriendo las rutas de Fase 1 y el sobre uniforme de error. Habilita el exportador autoritativo `cmd/export-contracts`.

**Acceptance criteria:**
- [x] La serialización JSON es 100% determinista (claves ordenadas y salida idéntica entre ejecuciones consecutivas).
- [x] El catálogo de errores incluye los 12 códigos exactos de `docs/api-v1.md` §1.1 con su código HTTP y el catálogo de sync cubre todas las acciones de `docs/api-v1.md` §3 indicando modo (`offline_and_online` vs `online_only`).
- [x] Las pruebas unitarias validan consistencia entre los códigos de error de `httputil`, las acciones aceptadas por `internal/sync` y los esquemas generados.

**Verification:**
- [x] Focused tests: `go test -count=1 -v ./internal/contracts/...`
- [x] Build or broader check: `go vet ./...`
- [x] Manual check: inspeccionar la salida generada en memoria verificando `camelCase`, tipos decimales monetarios como `string` (`^\d+\.\d{2}$`) y formato `uuid`/RFC 3339.

**Dependencies:** T10, T16, T18

**Files likely touched:**
- `internal/contracts/error_codes.go`
- `internal/contracts/sync_operations.go`
- `internal/contracts/openapi.go`
- `internal/contracts/contracts_test.go`

**Estimated scope:** M

---

## T20: Implementar `cmd/export-contracts --check` para exportar `contracts/api-v1/`

**Status:** Done

**Description:** Implementar el ejecutable `cmd/export-contracts` que escribe los artefactos autoritativos en `contracts/api-v1/` (`openapi.json`, `error-codes.json`, `sync-operations.json`, `schemas.json`) y ofrece la bandera `--check` para fallar con código de salida distinto de cero si existe cualquier deriva entre el código y los archivos comprometidos. Completa la Fase 1 y entrega la frontera contractual lista para ser fijada (*vendored*) por el repositorio hermano `magatzem`.

**Acceptance criteria:**
- [x] `go run ./cmd/export-contracts` genera `contracts/api-v1/{openapi,error-codes,sync-operations,schemas}.json` de forma reproducible.
- [x] `go run ./cmd/export-contracts --check` retorna código `0` cuando los archivos coinciden y falla con diagnóstico claro ante cualquier modificación manual.
- [x] Todo el paquete de verificación de `AGENTS.md` (`go vet ./...`, `go test -count=1 -v ./...` y `go run ./cmd/export-contracts --check`) pasa sin advertencias ni errores (`-race` requiere CGO/compilador C no presente en este host).

**Verification:**
- [x] Focused tests: `go run ./cmd/export-contracts --check` y `go test -count=1 -v ./cmd/export-contracts/...`
- [x] Build or broader check: `go vet ./...; go test -count=1 -v ./...; go build ./...`
- [x] Manual check: confirmar que `contracts/api-v1/` contiene únicamente artefactos de contrato HTTP/Sync v1 (sin referencias a SQLite ni a crates Rust de `magatzem`).

**Dependencies:** T19

**Files likely touched:**
- `cmd/export-contracts/main.go`
- `contracts/api-v1/openapi.json`
- `contracts/api-v1/error-codes.json`
- `contracts/api-v1/sync-operations.json`
- `contracts/api-v1/schemas.json`

**Estimated scope:** M

---

## C08: After T19-T20 (Cierre de Fase 1)
- [x] Focused and full tests pass (`go test -count=1 -v ./...`; `-race` no disponible localmente por `CGO_ENABLED=0` sin `gcc`/`clang`/`cl`)
- [x] All binaries build (`go build ./...`) and `go vet ./...` passes
- [x] `go run ./cmd/export-contracts --check` passes and `contracts/api-v1/` is aligned with `docs/api-v1.md`
- [x] User review is complete
