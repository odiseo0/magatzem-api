# Task List: P-20261218-02-api-imports-exports-pdf

**Plan:** [plan.md](plan.md)
**Updated:** 2026-12-18

> Nota de entorno local (Windows PowerShell 5.1): anteponer `$env:PATH = "C:\Program Files\Go\bin;$env:PATH"` si `go` no está en `PATH`.

---

## T01: Crear migración `0008_imports_exports_media_purposes.sql`, actualizar `TestSchemaIntegrityAudit` y `docs/database-schema.md`

**Status:** Done

**Description:** Añadir migración aditiva e idempotente `migrations/0008_imports_exports_media_purposes.sql` que amplíe `ck_mag_media_purpose` en `magatzem.media_assets` para admitir `'import_file'` y `'export_report'`, cree las 4 tablas `import_jobs`, `import_job_rows` (incluyendo `row_operation_id` UUIDv7 real, `row_status` y `committed_entity_id`), `import_mapping_templates` y `export_jobs` con aislamiento `(workspace_id, id)` e índices adecuados, y otorgue `SELECT, INSERT, UPDATE, DELETE` a `magatzem_runtime`. Actualizar `internal/platform/db/migrations_0003_test.go` (`tableCount` de `24` a `28`, añadiendo `0007` y `0008` a `expectedMigrations`) y documentar el esquema en `docs/database-schema.md`.

**Acceptance criteria:**
- [x] `cmd/migrate` y `TestSchemaIntegrityAudit` aplican `0008` idempotemente pasando la aserción exacta de `28` tablas y permisos de `magatzem_runtime`.
- [x] `import_jobs`, `import_job_rows`, `import_mapping_templates` y `export_jobs` cumplen `UUIDv7`, `isfinite`, claves foráneas compuestas por `workspace_id` y `created_by_user_id NOT NULL`.
- [x] `docs/database-schema.md` documenta las nuevas tablas, restricciones y los valores de `purpose`.

**Verification:**
- [x] Focused tests: `go test -count=1 -v ./internal/platform/db/... -run "TestMigration|TestSchemaIntegrityAudit"`
- [x] Build or broader check: `go vet ./...`
- [x] Manual check: confirmar en `magatzem.schema_migrations` la aplicación de `0008`.

**Dependencies:** None

**Files likely touched:**
- `migrations/0008_imports_exports_media_purposes.sql`
- `internal/platform/db/migrations_0003_test.go`
- `internal/platform/db/migrations_0008_test.go`
- `docs/database-schema.md`

**Estimated scope:** M

---

## T02: Extender `internal/platform/storage` (`GetObject`, `PutObject`, `DeleteObject`) y actualizar mocks S3

**Status:** Done

**Description:** Añadir `GetObject` (devolviendo `io.ReadCloser` acotado por `io.LimitReader`), `PutObject` y `DeleteObject` a la interfaz `storage.ObjectStore` y a `GarageClient`, separando el cliente/timeout de streaming gobernado por `context.Context` del `Timeout: 10s` usado en presign/head para soportar objetos de hasta `25 MiB`. Actualizar el servidor HTTP S3 mock en `internal/platform/storage/garage_test.go` y `internal/media/application/service_test.go` (`startMockGarageServer` soportando `DELETE`).

**Acceptance criteria:**
- [x] `GarageClient` implementa `GetObject`, `PutObject` y `DeleteObject` con `UsePathStyle`, compatibilidad Garage SigV4 y sin timeouts fijos de `10s` en transferencias streaming.
- [x] `startMockGarageServer` y `garage_test.go` cubren subida, lectura streaming, límite de bytes y borrado compensatorio.

**Verification:**
- [x] Focused tests: `go test -count=1 -v ./internal/platform/storage/... ./internal/media/application/...`
- [x] Build or broader check: `go vet ./...`
- [x] Manual check: inspeccionar que errores S3 en `PutObject`/`GetObject`/`DeleteObject` nunca filtran credenciales.

**Dependencies:** T01

**Files likely touched:**
- `internal/platform/storage/garage.go`
- `internal/platform/storage/garage_test.go`
- `internal/media/application/service_test.go`

**Estimated scope:** S

---

## T03: Endurecer `internal/media` (`import_file` / `export_report`, RBAC en `presign-download` e `InsertReady`)

**Status:** Done

**Description:** Ampliar `internal/media` para admitir `PurposeImportFile` (`import_file`) y `PurposeExportReport` (`export_report`) junto a `.xlsx` y `.csv`; exigir `PermInventoryManage` (y actor humano) para `import_file` en `PresignUpload` y `Confirm`; rechazar `export_report` (`400 VALIDATION_ERROR`) en `POST /v1/media/presign-upload` y `POST /v1/media/{mediaId}/confirm`; rechazar deterministamente con `403 FORBIDDEN_PERMISSION` en `GET /v1/media/{mediaId}/presign-download` (tanto para humano `inventory_read` como para token `inventory:read`) cuando `purpose IN ('import_file', 'export_report')`; añadir `EnsureReadyMediaWithPurposesTx` (devolviendo `ErrMediaNotConfirmed` si no existe, no está `ready` o el `purpose` no coincide); y agregar `InsertReady` / `MarkDeleted` en `media/repository` con compensación S3 `DeleteObject` ante fallos de DB.

**Acceptance criteria:**
- [x] `GET /v1/media/{mediaId}/presign-download` devuelve `403 FORBIDDEN_PERMISSION` ante `import_file` o `export_report`; `POST /v1/media/presign-upload` y `confirm` exigen `inventory_manage` para `import_file` y rechazan `export_report` (`400`).
- [x] `EnsureReadyMediaWithPurposesTx` verifica `status = 'ready'` y `purpose` permitido, devolviendo `ErrMediaNotConfirmed`.
- [x] `InsertReady` permite a `exports` e `imports` registrar activos generados por el servidor tras `PutObject` limpiando en S3 si falla la TX.

**Verification:**
- [x] Focused tests: `go test -count=1 -v ./internal/media/...`
- [x] Build or broader check: `go vet ./...`
- [x] Manual check: confirmar con test HTTP que un token o miembro `inventory_read` no puede descargar ni confirmar `import_file`/`export_report`.

**Dependencies:** T01, T02

**Files likely touched:**
- `internal/media/domain/media.go`
- `internal/media/domain/media_test.go`
- `internal/media/repository/postgres.go`
- `internal/media/repository/postgres_test.go`
- `internal/media/application/service.go`

**Estimated scope:** M

---

## T04: Aplicar validación de `purpose` en `internal/inventory` (`ItemService`, `IncidentService`, `mediaReadyAdapter`)

**Status:** Done

**Description:** Actualizar `MediaValidator` y `ensureMediaReadyTx` en `internal/inventory/application/{common.go,item_service.go,incident_service.go}`, el respaldo `CheckMediaReady` en `internal/inventory/repository/item_repo.go`, y el adaptador `mediaReadyAdapter` en `cmd/api/main.go` para exigir `purpose = 'item_photo'` en artículos y `purpose IN ('incident_photo', 'item_photo')` en incidencias, garantizando que cualquier desajuste devuelva `409 MEDIA_NOT_CONFIRMED` (`invdomain.ErrMediaNotConfirmed`) y jamás `500 INTERNAL_ERROR`.

**Acceptance criteria:**
- [x] Crear o editar un artículo o incidencia referenciando un `mediaId` con `purpose = 'import_file'` o `'export_report'` responde exactamente `409 MEDIA_NOT_CONFIRMED`.
- [x] Tanto la ruta con `MediaValidator` inyectado como la ruta fallback `s.repo.CheckMediaReady` validan `purpose`.

**Verification:**
- [x] Focused tests: `go test -count=1 -v ./internal/inventory/...`
- [x] Build or broader check: `go vet ./...; go build ./cmd/api`
- [x] Manual check: verificar mapeo `ErrMediaNotConfirmed` en `mediaReadyAdapter` de `cmd/api/main.go`.

**Dependencies:** T03

**Files likely touched:**
- `internal/inventory/application/common.go`
- `internal/inventory/application/item_service.go`
- `internal/inventory/application/incident_service.go`
- `internal/inventory/repository/item_repo.go`
- `cmd/api/main.go`

**Estimated scope:** S

---

## T05: Añadir configuración `GOTENBERG_*` opcional, `internal/platform/pdf` y `docker/gotenberg/Dockerfile`

**Status:** Done

**Description:** Extender `internal/platform/config` con `GOTENBERG_URL` (opcional en dev), `GOTENBERG_TIMEOUT`, `GOTENBERG_MAX_CONCURRENCY` y credenciales opcionales en variables separadas redactadas en `LogValue()`/`String()` (sin credenciales en la URL); implementar `internal/platform/pdf` (`PDFRenderer` + `GotenbergClient` enviando `multipart/form-data` a `/forms/chromium/convert/html` con `index.html`, `header.html`, `footer.html`, adjuntos locales, `printBackground`, `preferCssPageSize`, `marginTop/Bottom`, semáforo acotado y tope de **`20s`** para peticiones síncronas `< HTTP_WRITE_TIMEOUT=30s`); y crear `docker/gotenberg/Dockerfile` fijado en imagen parcheada **`gotenberg/gotenberg:8.32`+** con fuentes locales y flags de hardening (`--chromium-disable-javascript=true`, `--chromium-deny-private-ips=true`, `--chromium-deny-public-ips=true`, `--chromium-deny-list`, `--chromium-restart-after=500`, `--chromium-max-queue-size=20`, `--libreoffice-disable-routes=true`).

**Acceptance criteria:**
- [x] `cmd/api` arranca sin `GOTENBERG_URL` configurado; credenciales opcionales jamás aparecen en `slog` o `String()`.
- [x] `GotenbergClient` respeta semáforo y timeouts, envía adjuntos locales y pasa todas las pruebas contra `httptest.Server` mock.
- [x] `docker/gotenberg/Dockerfile` fija versión parcheada (`8.32+`) y documenta todas las banderas de seguridad v8.

**Verification:**
- [x] Focused tests: `go test -count=1 -v ./internal/platform/config/... ./internal/platform/pdf/...`
- [x] Build or broader check: `go vet ./...; go build ./cmd/api`
- [x] Manual check: inspeccionar los campos multipart capturados por el mock en `gotenberg_test.go`.

**Dependencies:** None

**Files likely touched:**
- `internal/platform/config/config.go`
- `internal/platform/config/config_test.go`
- `internal/platform/pdf/gotenberg.go`
- `internal/platform/pdf/gotenberg_test.go`
- `docker/gotenberg/Dockerfile`

**Estimated scope:** M

---

## C01: Checkpoint de Infraestructura (`T01`–`T05`)
- [x] `go vet ./...`, `go build ./cmd/api` y tests de `platform/db` (`TestMigration` + `TestSchemaIntegrityAudit`), `platform/storage`, `platform/pdf`, `platform/config`, `media` e `inventory` pasan en verde
- [x] Bloqueo `403` en `presign-download` y `409 MEDIA_NOT_CONFIRMED` ante `purpose` inválido verificados con tests negativos
- [x] Revisión y aprobación del usuario completada

---

## T06: Añadir `excelize/v2 >= v2.11.0` e implementar `internal/exports/domain` puro

**Status:** Done

**Description:** Incorporar `github.com/xuri/excelize/v2` (`>= v2.11.0`, parcheada contra `CVE-2026-59161`) en `go.mod` / `go.sum`, e implementar `internal/exports/domain` 100 % puro (cero imports de `net/http`, `pgx`, `excelize` ni SDK S3): enums `ReportKind`, `ExportFormat`, `JobStatus`, sanitizador OWASP Formula Injection (`=`, `+`, `-`, `@`, `\t`, `\r` incluso tras espacios iniciales), formato decimal exacto desde centavos (`int64`/`*big.Int`, nunca `float64`) y generadores vectoriales `<svg>` inline para códigos QR y Code 128.

**Acceptance criteria:**
- [x] `internal/exports/domain` no importa librerías de red, BD, Excel ni S3.
- [x] El sanitizador neutraliza fórmulas peligrosas y los generadores SVG producen marcado XML válido para QR y Code 128.

**Verification:**
- [x] Focused tests: `go test -count=1 -v ./internal/exports/domain/...`
- [x] Build or broader check: `go vet ./...`
- [x] Manual check: confirmar en `go.mod` versión `>= v2.11.0` de `excelize/v2`.

**Dependencies:** None

**Files likely touched:**
- `go.mod`
- `go.sum`
- `internal/exports/domain/exports.go`
- `internal/exports/domain/barcode_svg.go`
- `internal/exports/domain/exports_test.go`

**Estimated scope:** M

---

## T07: Implementar `internal/exports/excel` (`StreamWriter`, CSV UTF-8 BOM y plantillas inteligentes `.xlsx`)

**Status:** Done

**Description:** Implementar adaptador de escritura `.xlsx` usando `excelize.NewStreamWriter` (columnas de identificadores forzadas como texto `@` y montos sin `float64`), escritor CSV UTF-8 con BOM (`\xEF\xBB\xBF`) y delimitador configurable (`,` / `;`) aplicando sanitización OWASP Formula Injection en todo campo de usuario, más generador de **plantillas inteligentes `.xlsx`** para cada entidad importable (`locations`, `suppliers`, `items`, `item_uoms`, `rfid_tags`, `initial_stock`) con columnas de códigos preformateadas en Texto `@`, listas desplegables (*Data Validation*) y cabeceras congeladas.

**Acceptance criteria:**
- [x] Cero payloads de fórmula (`=HYPERLINK(...)`, `+1+1`, etc.) salen sin comilla neutra en CSV o `.xlsx`.
- [x] Las plantillas `.xlsx` generadas se validan leyéndolas con `excelize`, comprobando formato Texto `@`, *Data Validation* y paneles congelados.

**Verification:**
- [x] Focused tests: `go test -count=1 -v ./internal/exports/excel/...`
- [x] Build or broader check: `go vet ./...`
- [x] Manual check: verificar que `StreamWriter` llama siempre a `Flush()` y `defer f.Close()`.

**Dependencies:** T06

**Files likely touched:**
- `internal/exports/excel/writer.go`
- `internal/exports/excel/templates.go`
- `internal/exports/excel/writer_test.go`

**Estimated scope:** M

---

## T08: Implementar plantillas `html/template` operativas para Gotenberg v8

**Status:** Done

**Description:** Implementar el renderizador base `internal/exports/pdf` usando `html/template` + `//go:embed` para documentos operativos y analíticos: Orden de Reposición formal, Kardex de movimientos, Acta de Conteo Cíclico y Reporte Ejecutivo Semanal (4 KPIs + ABC + ROP/EOQ), con `header.html` / `footer.html` llevando estilos inline (`font-size` explícito, `.pageNumber`, `.totalPages`), CSS `@page`, `tabular-nums` y `thead { display: table-header-group }`.

**Acceptance criteria:**
- [x] Cualquier payload HTML/script (`<script>`, `<iframe src="http://169.254.169.254/...">`) en nombres o notas queda escapado por `html/template`.
- [x] Ninguna plantilla contiene `<script>` ni URLs externas `http://`/`https://`.

**Verification:**
- [x] Focused tests: `go test -count=1 -v ./internal/exports/pdf/... -run "TestRenderOperational"`
- [x] Build or broader check: `go vet ./...`
- [x] Manual check: validar presencia de `@page`, `font-size` en `header/footer` y `tabular-nums`.

**Dependencies:** T05, T06

**Files likely touched:**
- `internal/exports/pdf/renderer.go`
- `internal/exports/pdf/templates/layout.go`
- `internal/exports/pdf/templates/restock_order.html`
- `internal/exports/pdf/templates/kardex_cycle_kpis.html`
- `internal/exports/pdf/renderer_test.go`

**Estimated scope:** M

---

## T09: Implementar plantillas `html/template` visuales (Catálogo con fotos locales y Planchas de Etiquetas)

**Status:** Done

**Description:** Añadir a `internal/exports/pdf` las plantillas visuales: (1) **Catálogo Visual con Fotos** (estilo Sortly) referenciando únicamente adjuntos locales descargados desde Garage por Go en el mismo multipart (`src="img_<id>.<ext>"`), y (2) **Planchas de Etiquetas QR/Code 128** configurables para hoja adhesiva estándar (A4/Carta) o rollo térmico (`50x30 mm`, `100x50 mm`) incrustando los SVG inline generados en `T06` con `qrToken` / código de barras.

**Acceptance criteria:**
- [x] Las imágenes en Catálogo Visual se adjuntan como archivos locales en el multipart sin referencias HTTP externas.
- [x] Las etiquetas incrustan `<svg>` inline válido y preservan escape contextual en títulos/SKUs.

**Verification:**
- [x] Focused tests: `go test -count=1 -v ./internal/exports/pdf/... -run "TestRenderVisual"`
- [x] Build or broader check: `go vet ./...`
- [x] Manual check: validar generación multipart de etiquetas y catálogo visual con fotos mock.

**Dependencies:** T05, T06, T08

**Files likely touched:**
- `internal/exports/pdf/templates/catalog_visual.html`
- `internal/exports/pdf/templates/labels.html`
- `internal/exports/pdf/visual.go`
- `internal/exports/pdf/visual_test.go`

**Estimated scope:** M

---

## T10: Implementar `internal/exports/{repository,application,http}`, worker `SKIP LOCKED` y cablear `cmd/api/main.go`

**Status:** Done

**Description:** Implementar repositorio PostgreSQL (`export_jobs`), servicio síncrono (plantillas `GET /v1/imports/templates/{entity}/xlsx` con `inventory_manage`, `GET /v1/restock-orders/{orderId}/pdf`, `GET /v1/cycle-counts/{cycleCountId}/pdf`, `GET /v1/analytics/weekly-kpis/pdf` y `POST /v1/exports/labels/pdf`) y asíncrono (`POST /v1/exports` → `202` → worker en proceso con `FOR UPDATE SKIP LOCKED`, contexto desacoplado, recuperación de jobs al arrancar, lectura en `WithRepeatableReadTx` cerrada antes de descargar fotos/renderizar/subir a Garage vía `PutObject` + `InsertReady` con compensación `DeleteObject`, drenaje limpio en apagado con `sigCtx`), más descarga RBAC `GET /v1/exports/{jobId}` y `GET /v1/exports/{jobId}/download` (exigiendo `analytics_read` en reportes analíticos y `inventory_read` en operativos; `403` para `integration_token`), cableado en `cmd/api/main.go`.

**Acceptance criteria:**
- [x] Cero I/O a Garage o Gotenberg dentro de transacciones DB; `GOTENBERG_URL` ausente devuelve `503` con `code: "INTERNAL_ERROR"` en endpoints PDF sin afectar Excel/CSV.
- [x] Un miembro con `inventory_read` sin `analytics_read` recibe `403 FORBIDDEN_PERMISSION` en `/v1/analytics/weekly-kpis/pdf`, al crear un export analítico y al descargarlo; `integration_token` siempre recibe `403`.

**Verification:**
- [x] Focused tests: `go test -count=1 -v ./internal/exports/...`
- [x] Build or broader check: `go vet ./...; go build ./cmd/api`
- [x] Manual check: validar flujo completo `POST /v1/exports` → worker → `GET /v1/exports/{jobId}/download` y `GET /v1/imports/templates/items/xlsx` con mock S3 + mock Gotenberg.

**Dependencies:** T03, T07, T08, T09

**Files likely touched:**
- `internal/exports/repository/postgres.go`
- `internal/exports/application/service.go`
- `internal/exports/http/handler.go`
- `internal/exports/application/service_test.go`
- `cmd/api/main.go`

**Estimated scope:** M

---

## C02: Checkpoint de Exportaciones Excel/CSV y PDF (`T06`–`T10`)
- [x] `go vet ./...`, `go build ./cmd/api` y `go test -count=1 -v ./internal/exports/...` pasan en verde
- [x] Sanitización OWASP Formula Injection, escape XSS, timeout `20s` < `HTTP_WRITE_TIMEOUT=30s`, fotos locales y RBAC `analytics_read` vs `inventory_read` verificados
- [ ] Revisión y aprobación del usuario completada

---

## T11: Implementar `internal/imports/domain` puro (reglas reales ES/LatAm, *magic bytes*, 1904 y moneda exacta)

**Status:** Done

**Description:** Implementar dominio puro de importación masiva (cero imports de `net/http`, `pgx` o `excelize`) cubriendo: entidad canónica (`locations`, `suppliers`, `items`, `item_uoms`, `rfid_tags`, `initial_stock`), validación de *magic bytes* (`PK\x03\x04` para `.xlsx`, libre de `\x00` para `.csv`), eliminación de UTF-8 BOM y decodificación `Windows-1252`/`UTF-16`, autodetección de delimitadores (`,`, `;`, `\t`), parser monetario decimal exacto a centavos (`int64`/`*big.Int`, `dot_decimal`/`comma_decimal`), conversión de fechas seriales 1900/1904 + `dateFormat` explícito (`iso`, `dmy`, `mdy`), rechazo de notación científica (`E+`) en códigos, detección de fórmulas rotas (`#REF!`, `#N/A`, `#DIV/0!`) y filas heurísticas `TOTAL`, tabla de sinónimos ES/EN normalizados y `custom_attributes` exclusivamente opt-in.

**Acceptance criteria:**
- [x] Cubiertos con unit tests: EAN-13 `7.59123E+12`, CSV `;` + coma decimal `1.250,50`, Windows-1252, fechas 1904 y ambiguas `05/06/2026`, `#REF!` y *magic bytes* falsificados.
- [x] Cero uso de `float64` en montos monetarios y cero imports de infraestructura.

**Verification:**
- [x] Focused tests: `go test -count=1 -v ./internal/imports/domain/...`
- [x] Build or broader check: `go vet ./...`
- [x] Manual check: confirmar catálogo de sinónimos ES/EN y mensajes de error por fila/columna.

**Dependencies:** None

**Files likely touched:**
- `internal/imports/domain/imports.go`
- `internal/imports/domain/parsers.go`
- `internal/imports/domain/mapping.go`
- `internal/imports/domain/imports_test.go`

**Estimated scope:** M

---

## T12: Implementar `internal/imports/reader` (streaming `.xlsx`/`.csv` y generador `error_report.xlsx`)

**Status:** Done

**Description:** Implementar lectura en *streaming* de `.xlsx` mediante `f.Rows(sheet)` (jamás `GetRows()`), `excelize.Options{UnzipSizeLimit, UnzipXMLSizeLimit, RawCellValue: true}`, inspección de época 1904 con `props, err := f.GetWorkbookProps()` (`props.Date1904`), detección de hojas ocultas y celdas combinadas (`GetMergeCells`), `defer f.Close()`, lector CSV con manejo de BOM/encoding/delimitador, validación de *magic bytes* al abrir el stream y generador `error_report.xlsx` (copiando fila original + `error_reason` + resaltado visual + sanitización Formula Injection).

**Acceptance criteria:**
- [x] El lector usa exclusivamente `f.Rows()`, respeta `UnzipSizeLimit`/`UnzipXMLSizeLimit` y lee `GetWorkbookProps().Date1904`.
- [x] `error_report.xlsx` genera un libro `.xlsx` válido legible por `excelize` con solo las filas rechazadas y sus motivos.

**Verification:**
- [x] Focused tests: `go test -count=1 -v ./internal/imports/reader/...`
- [x] Build or broader check: `go vet ./...`
- [x] Manual check: probar contra `.xlsx` sintético 1904, celdas combinadas y Zip Bomb simulado excediendo `UnzipXMLSizeLimit`.

**Dependencies:** T07, T11

**Files likely touched:**
- `internal/imports/reader/reader.go`
- `internal/imports/reader/xlsx.go`
- `internal/imports/reader/csv.go`
- `internal/imports/reader/error_report.go`
- `internal/imports/reader/reader_test.go`

**Estimated scope:** M

---

## T13: Implementar `internal/imports/repository` sobre PostgreSQL (`SendBatch` / `unnest` y batch lookups `ANY`)

**Status:** Done

**Description:** Implementar repositorio `db.DBTX` para `import_jobs`, `import_job_rows` (inserción masiva mediante `SendBatch` o `INSERT ... unnest` sobre `db.DBTX` —sin `CopyFrom`—, persistiendo `row_operation_id` UUIDv7, `row_status` y `committed_entity_id`, más lectura/actualización por chunk dentro de la TX del caller), `import_mapping_templates` y consultas batch (`ANY($2)`) sin bucles N+1 sobre `locations`, `suppliers`, `items`, `item_uoms`, `rfid_tags` y **`batches`**.

**Acceptance criteria:**
- [x] Cero `Commit`/`Rollback` en repositorio y aislamiento estricto por `workspace_id`.
- [x] Consultas batch cubren todas las dependencias maestras incluyendo `batches` (estado, cuarentena y vencimiento).

**Verification:**
- [x] Focused tests: `go test -count=1 -v ./internal/imports/repository/...`
- [x] Build or broader check: `go vet ./...`
- [x] Manual check: validar actualización transaccional de `row_status = 'committed'` y consultas por lotes en PostgreSQL efímero.

**Dependencies:** T01

**Files likely touched:**
- `internal/imports/repository/postgres.go`
- `internal/imports/repository/postgres_test.go`

**Estimated scope:** M

---

## T14: Habilitar `emitSyncChange` diferido en `LocationService`, `SupplierService`, `ItemService` y `rfid/application.Service`

**Status:** Done

**Description:** Migrar las escrituras de `sync_change_log` en `LocationService.{CreateTx,UpdateTx}`, `SupplierService.{CreateTx,UpdateTx}`, `ItemService.{CreateTx,UpdateTx,UpsertItemUOMTx}` y `rfid/application.Service.{CreateTx,UpdateTx}` desde llamadas directas a `s.repo.AppendSyncChange` hacia `emitSyncChange` compatible con `WithDeferredSyncChanges` (usado ya en `MovementService`, `CycleCountService`, `RestockService`, `IncidentService`, `AlertTemplateService` y `rfid/application/scan_service`), eliminando el riesgo de deadlock AB-BA sobre `pg_advisory_xact_lock('mag_sync_log', workspace_id)` en chunks de carga masiva manteniendo intacto el comportamiento en endpoints individuales existentes.

**Acceptance criteria:**
- [x] Al ejecutar múltiples `CreateTx`/`UpdateTx`/`UpsertItemUOMTx` dentro de `WithDeferredSyncChanges(ctx)` + `FlushDeferredSyncChanges`, el lock asesor `mag_sync_log` se adquiere una sola vez al final de la TX tras los bloqueos de filas.
- [x] Todos los tests existentes de `inventory` y `rfid` continúan pasando sin regresiones.

**Verification:**
- [x] Focused tests: `go test -count=1 -v ./internal/inventory/application/... ./internal/rfid/application/...`
- [x] Build or broader check: `go vet ./...`
- [x] Manual check: inspeccionar que cada servicio maestro llama `emitSyncChange` y respeta el collector diferido.

**Dependencies:** None

**Files likely touched:**
- `internal/inventory/application/location_service.go`
- `internal/inventory/application/supplier_service.go`
- `internal/inventory/application/item_service.go`
- `internal/inventory/application/sync_defer.go`
- `internal/rfid/application/service.go`

**Estimated scope:** M

---

## T15: Implementar `Preview/Mapping` y `Dry-Run Validate` en `internal/imports/application`

**Status:** Done

**Description:** Implementar creación de job (`Create`: verifica `mediaId` listo con `purpose = "import_file"`, descarga vía Garage fuera de TX, valida *magic bytes*, detecta hojas/encoding/delimitador/cabeceras y propone mapeo automático), gestión de `import_mapping_templates` y **`Validate` (*dry-run*)** en streaming: valida tipos/reglas/duplicados intra-archivo y lookups batch contra PostgreSQL (incluyendo `batches` en cuarentena y `expiresAt < localToday` del workspace, y profundidad combinada `dbAncestorDepth + fileSubtreeDepth <= 64` en `locations`), exige el tope de `2,000` filas si la entidad es `initial_stock` o el modo es `all_or_nothing` (`25,000` en maestros `valid_only`), genera y persiste `row_operation_id` UUIDv7, y si `errorRows > 0` sube `error_report.xlsx` a Garage vía `PutObject` + `InsertReady`.

**Acceptance criteria:**
- [x] Durante `Create` y `Validate` jamás se alteran tablas operativas (`items`, `locations`, `suppliers`, `stock_balances`, `batches`, `rfid_tags`, `inventory_movements`).
- [x] `Validate` rechaza `initial_stock` o `all_or_nothing` con `> 2,000` filas, `expirable_consumable` sin lote/vencimiento o ya vencido respecto a `localToday`, y `locations` cuya profundidad combinada supere `64`.

**Verification:**
- [x] Focused tests: `go test -count=1 -v ./internal/imports/application/... -run "TestImportPreview|TestImportDryRun"`
- [x] Build or broader check: `go vet ./...`
- [x] Manual check: confirmar generación y descarga interna de `error_report.xlsx` en Garage mock.

**Dependencies:** T03, T12, T13

**Files likely touched:**
- `internal/imports/application/service.go`
- `internal/imports/application/validate_service.go`
- `internal/imports/application/service_test.go`

**Estimated scope:** M

---

## T16: Implementar `Commit` idempotente multi-entidad (`WithDeferredSyncChanges`, `upsert`, `item_uoms`, `initial_stock`)

**Status:** Done

**Description:** Implementar `Commit` controlado sobre un job validado (`inventory_manage`, `human-only`) soportando `importMode` (`create_only` vs `upsert`), políticas `all_or_nothing` (TX única `<= 2,000` filas si `errorRows == 0`) y `valid_only` (chunks de `200` filas por `db.WithTx`, bloqueada en `initial_stock`), ordenando deterministicamente (`locations` topológico raíz→hijos resolviendo `parentCode -> UUIDv7` entre chunks; el resto por clave estable / `(item_id ASC, location_id ASC)`). Cada TX de chunk corre dentro de `WithDeferredSyncChanges` + `FlushDeferredSyncChanges`, omite filas con `row_status = 'committed'`, lee `ExpectedVersion` bajo bloqueo para `UpdateTx` preservando campos no mapeados vía `domain.Optional{Set: false}`, llama `*Tx` existentes (`LocationService`, `SupplierService`, `ItemService` incluyendo `UpsertItemUOMTx`, `rfid/application.Service`, y `MovementService.RecordTx` con `manageReceipt=false`, `capture_method='manual'`, `reason="bulk_import:<jobId>:row_<n>"`), marca `row_status='committed'` + `committed_entity_id` en la misma TX y emite `audit_events`.

**Acceptance criteria:**
- [x] Reintentar `Commit` tras fallo parcial de chunk o sobre job ya `completed` es 100 % idempotente para las 6 entidades sin duplicar saldos ni generar `409` falsos.
- [x] `upsert` actualiza solo columnas mapeadas preservando el resto y falla limpio ante conflicto concurrente de versión.

**Verification:**
- [x] Focused tests: `go test -count=1 -v ./internal/imports/application/... -run "TestImportCommit"`
- [x] Build or broader check: `go vet ./...`
- [x] Manual check: confirmar en `inventory_movements`, `item_uoms`, `locations` y `sync_change_log` los datos asentados por una carga completa.

**Dependencies:** T14, T15

**Files likely touched:**
- `internal/imports/application/commit_service.go`
- `internal/imports/application/service_test.go`

**Estimated scope:** M

---

## T17: Implementar `internal/imports/http`, worker de recuperación/drenaje, `cmd/api/main.go` y E2E reales

**Status:** Done

**Description:** Exponer handlers HTTP estrictos (`ParseStrictQuery`, `DecodeJSON`, `SingleHeader`, `human-only` + `inventory_manage` uniforme en todo `/v1/imports*`) para: `POST /v1/imports`, `GET /v1/imports/{jobId}`, `POST /v1/imports/{jobId}/validate`, `POST /v1/imports/{jobId}/commit`, `GET /v1/imports/{jobId}/error-report`, y `GET|POST /v1/imports/mapping-templates` + `DELETE /v1/imports/mapping-templates/{templateId}`; conectar en `cmd/api/main.go` el worker acotado con recuperación al arranque y drenaje ordenado junto a `sigCtx`; y añadir pruebas HTTP E2E de todos los escenarios reales (EAN-13 científico, CSV español `;` en CP-1252, `.xlsx` 1904, caducable sin lote/vencido bloqueado, descarga RBAC `error-report` y rechazo `403` para `integration_token`).

**Acceptance criteria:**
- [x] Todos los endpoints `/v1/imports*` rechazan tokens de integración y usuarios sin `inventory_manage` con `403`.
- [x] Pruebas HTTP E2E cubren el flujo completo Garage mock → Preview → Validate → `error-report` → archivo corregido → Commit → lectura en catálogo/Kardex/Sync.

**Verification:**
- [x] Focused tests: `go test -count=1 -v ./internal/imports/...`
- [x] Build or broader check: `go vet ./...; go build ./cmd/api`
- [x] Manual check: probar carga con concurrencia simulada verificando cero deadlocks ni fugas de worker al cerrar `sigCtx`.

**Dependencies:** T15, T16

**Files likely touched:**
- `internal/imports/http/handler.go`
- `internal/imports/http/handler_test.go`
- `cmd/api/main.go`

**Estimated scope:** M

---

## C03: Checkpoint de Cargas Masivas (`T11`–`T17`)
- [x] `go vet ./...`, `go build ./cmd/api` y `go test -count=1 -v ./internal/imports/...` pasan en verde
- [x] Casos reales críticos, `sync_defer` anti-deadlock, `row_status` idempotente, `batches`/`localToday` y `upsert` verificados
- [ ] Revisión y aprobación del usuario completada

---

## T18: Actualizar `docs/api-v1.md`, `internal/contracts` y verificar `export-contracts --check` + suite completa

**Status:** Done

**Description:** Documentar todos los nuevos endpoints, errores, esquemas (`ClientUploadMediaPurpose` separado de `MediaPurpose`, reutilizando `INTERNAL_ERROR` para `503`) y permisos de `exports`, `imports` y `media` en `docs/api-v1.md`; actualizar `internal/contracts/{openapi.go,schemas.go,contracts_test.go}` (incluyendo `opCount` y valores exactos de `MediaPurpose`); ejecutar `go run ./cmd/export-contracts` y validar `go run ./cmd/export-contracts --check`, `TestOpenAPIRoutesMatchLiveServeMux`, `go vet ./...`, `go build ./...` y la suite completa `go test -count=1 -v -p 1 ./...`.

**Acceptance criteria:**
- [x] `docs/api-v1.md`, `internal/contracts/*` y `contracts/api-v1/` están 100 % alineados con `cmd/api/main.go` (`TestOpenAPIRoutesMatchLiveServeMux` en verde y cero rutas wildcard parciales).
- [x] `go run ./cmd/export-contracts --check`, `go vet ./...`, `go build ./...` y la suite completa `go test -count=1 -v -p 1 ./...` pasan al 100 % sin advertencias ni tests omitidos.

**Verification:**
- [x] Focused tests: `go test -count=1 -v ./internal/contracts/... ./cmd/export-contracts/...`
- [x] Build or broader check: `go run ./cmd/export-contracts --check; go vet ./...; go build ./...; go test -count=1 -v -p 1 ./...`
- [x] Manual check: confirmar que las rutas v1 de Fase 1+2 conservan compatibilidad exacta sin regresiones.

**Dependencies:** T10, T17

**Files likely touched:**
- `docs/api-v1.md`
- `internal/contracts/openapi.go`
- `internal/contracts/schemas.go`
- `internal/contracts/contracts_test.go`

**Estimated scope:** M

---

## C04: Checkpoint Final — Cargas Masivas, Exportación y PDFs con Gotenberg (`T01`–`T18`)
- [x] `go run ./cmd/export-contracts --check`, `go vet ./...`, `go build ./...` y `go test -count=1 -v -p 1 ./...` pasan al 100 %
- [x] Documentación (`api-v1.md`, `database-schema.md`, `contracts/api-v1/`) sincronizada sin deriva
- [ ] Revisión y aprobación final del usuario
