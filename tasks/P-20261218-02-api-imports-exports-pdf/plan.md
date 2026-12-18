# P-20261218-02-api-imports-exports-pdf: Cargas Masivas (Excel/CSV), Exportación Segura y PDFs con Gotenberg (`magatzem-api`)

**Status:** Completed
**Created:** 2026-12-18
**Updated:** 2026-12-18
**Task list:** [todo.md](todo.md)
**Planes previos relacionados:** [P-20261217-01-api-foundation](../P-20261217-01-api-foundation/plan.md) (`Completed`) · [P-20261218-01-api-phase2-operations](../P-20261218-01-api-phase2-operations/plan.md) (`Completed`)

## Overview

Implementar en `magatzem-api` las capacidades completas de importación masiva blindada (`.xlsx` / `.csv`), exportación segura Excel/CSV y generación *self-hosted* de PDFs con **Gotenberg v8** descritas en [docs/investigacion-importacion-exportacion-pdf.md](../../docs/investigacion-importacion-exportacion-pdf.md) y [docs/roadmap.md](../../docs/roadmap.md), resolviendo todas las restricciones transaccionales, contractuales y de seguridad del repositorio actual.

### Alcance explícitamente fuera de este plan

- Modificaciones en el repositorio hermano `magatzem` (Rust/GPUI/SQLite); se mantiene compatibilidad binaria con sus tablas SQLite y contratos v1.
- Conversión de documentos Office mediante LibreOffice en Gotenberg (`--libreoffice-disable-routes=true`).
- Workers periódicos de purga TTL en Garage y envío programado de alertas por email/WhatsApp (se mantienen como fase operativa en [docs/roadmap.md](../../docs/roadmap.md)).

## Source of Truth

- Investigación auditada, comparativa y 15 hallazgos técnicos: [docs/investigacion-importacion-exportacion-pdf.md](../../docs/investigacion-importacion-exportacion-pdf.md)
- Investigación funcional base (4 momentos, Kardex, FEFO, ABC/ROP/EOQ, KPIs): [docs/investigacion-inicial.md](../../docs/investigacion-inicial.md)
- Guía del repositorio e invariantes: [AGENTS.md](../../AGENTS.md)
- Esquema actual y contrato HTTP v1: [docs/database-schema.md](../../docs/database-schema.md), [docs/api-v1.md](../../docs/api-v1.md)

### Dependencias y referencias verificadas (`docs-first-framework-code`)

- **`github.com/xuri/excelize/v2` (`>= v2.11.0`):** versión mínima obligatoria contra DoS por fila (`CVE-2026-59161`), usando `f.Rows()` en streaming, `StreamWriter`, `Options{UnzipSizeLimit, UnzipXMLSizeLimit, RawCellValue: true}`, `f.GetWorkbookProps().Date1904` y `ExcelDateToTime`.
- **`golang.org/x/text/encoding/charmap` / `unicode`:** decodificación controlada de CSV heredados `Windows-1252` / `UTF-16` a UTF-8.
- **Gotenberg v8 (`gotenberg/gotenberg:8.32`+):** `/forms/chromium/convert/html` con `--chromium-disable-javascript=true`, `--chromium-deny-private-ips=true`, `--chromium-deny-public-ips=true`, `--chromium-deny-list`, `--chromium-restart-after=500`, `--chromium-max-queue-size=20` y `--libreoffice-disable-routes=true`.

## Architecture Decisions & Shared Frozen Contracts

1. **Propiedad por componente y límites hexagonales:**
   - `internal/platform/storage`: extiende `ObjectStore` con `GetObject`, `PutObject` y `DeleteObject` (streaming acotado con timeout propio gobernado por `context.Context`, separado del timeout `10s` de presign/head).
   - `internal/platform/pdf`: cliente `GotenbergClient` tras interfaz estrecha `PDFRenderer` con semáforo de concurrencia, límite síncrono **`20s`** (`< HTTP_WRITE_TIMEOUT=30s`) y arranque opcional sin `GOTENBERG_URL` (`503` con `code: "INTERNAL_ERROR"` en endpoints PDF; Excel/CSV siguen operativos). Credenciales opcionales separadas de la URL y redactadas en `LogValue()`/`String()`.
   - `internal/exports/{domain,excel,pdf,repository,application,http}`: `domain` puro (sanitizador OWASP CSV/Formula Injection, validadores, SVG inline QR/Code128); dueño de `GET /v1/imports/templates/{entity}/xlsx` *(segmento entero compatible con `http.ServeMux` Go 1.22+ sin colisión con `/v1/imports/{jobId}/error-report`, nunca `{entity}.xlsx`)*, exportaciones PDF síncronas y jobs asíncronos `/v1/exports*`.
   - `internal/imports/{domain,reader,repository,application,http}`: `domain` puro (validación *magic bytes* `PK\x03\x04` / CSV sin `\x00`, BOM/Windows-1252/UTF-16, autodetección `;`/`,`/`\t`, montos exactos en centavos sin `float64`, fechas 1900/1904 + `dateFormat`, rechazo de notación científica y fórmulas rotas, sinónimos y `custom_attributes` opt-in). Consume `*Tx` existentes (`LocationService`, `SupplierService`, `ItemService`, `MovementService.RecordTx`, `rfid/application.Service`) sin importar `inventory/repository` ni `rfid/repository`.
2. **Aislamiento RBAC y ciclo de vida de `media_assets`:**
   - `POST /v1/media/presign-upload` y `POST /v1/media/{mediaId}/confirm`: **exigen `inventory_manage`** cuando `purpose = "import_file"` y **rechazan `purpose = "export_report"`** (`400 VALIDATION_ERROR`).
   - `GET /v1/media/{mediaId}/presign-download` (que admite `inventory_read` o scope `inventory:read`): **rechaza deterministamente con `403 FORBIDDEN_PERMISSION`** cuando `purpose IN ('import_file', 'export_report')`.
   - Las descargas pasan exclusivamente por `GET /v1/exports/{jobId}/download` (exige `analytics_read` para `weekly_kpis` / `abc_classification` / `replenishment`, o `inventory_read` para reportes operativos) y `GET /v1/imports/{jobId}/error-report` / `GET /v1/imports/{jobId}` (siempre `inventory_manage`).
   - `EnsureReadyMediaWithPurposesTx` y el respaldo `inventory/repository.CheckMediaReady` validan `purpose` (`item_photo` para artículos; `incident_photo`/`item_photo` para incidencias) y devuelven `ErrMediaNotConfirmed` (`409 MEDIA_NOT_CONFIRMED`) si no coincide (evitando `500` en `mediaReadyAdapter`).
   - `internal/media/repository` añade `InsertReady` y `MarkDeleted` para activos generados por el servidor (`export_report` / `error_report.xlsx`) con compensación `DeleteObject` si falla el commit DB.
3. **Actor humano obligatorio, prevención de deadlock (`sync_defer`) e idempotencia real:**
   - Todos los endpoints `/v1/exports*` e `/v1/imports*` exigen `principal.Kind == PrincipalUser` (`403 FORBIDDEN_PERMISSION` a `integration_token`).
   - `LocationService`, `SupplierService`, `ItemService` y `rfid/application.Service` migran a `emitSyncChange` diferido (`T14`) antes de habilitar `Commit` por chunks (`T16`), y cada TX de chunk envuelve el trabajo en `invapp.WithDeferredSyncChanges` + `FlushDeferredSyncChanges` para eliminar riesgo de interbloqueo AB-BA sobre `pg_advisory_xact_lock('mag_sync_log', ws)`.
   - `import_job_rows` guarda `row_operation_id` UUIDv7 real (`ck_mag_mov_op_v7`), `row_status` (`pending | valid | error | committed | skipped`) y `committed_entity_id` dentro de la misma TX de chunk. Los reintentos omiten filas `committed`; `initial_stock` invoca `MovementService.RecordTx` con `manageReceipt = false`, `capture_method = 'manual'` y `reason = "bulk_import:<jobId>:row_<n>"`.
   - Se definen explícitamente `importMode` (`create_only` vs `upsert`), claves naturales de emparejamiento (`locations.code`, `suppliers.name`, `items.sku` o `barcode`, `item_uoms.(item_id, uom_code)`, `rfid_tags.epc`), lectura bloqueada de `ExpectedVersion` en TX para `UpdateTx` y preservación de campos no mapeados mediante `domain.Optional{Set: false}`.
4. **Worker asíncrono, límites y catálogo exacto de endpoints:**
   - Catálogo único de entidades importables: `locations`, `suppliers`, `items`, `item_uoms`, `rfid_tags`, `initial_stock`. Topes: `25 MiB` por archivo, `2,000` filas para `initial_stock` y `all_or_nothing` (validado en `Validate`), `25,000` filas para maestros en `valid_only` (chunks de `200` filas).
   - Worker acotado en `cmd/api`: reclama jobs `queued` mediante `FOR UPDATE SKIP LOCKED`, ejecuta con `context` desacoplado de la petición HTTP, recupera jobs atascados en `running`/`committing` al arrancar y drena ordenadamente con `sigCtx`.
   - Endpoints nuevos congelados (`T10`, `T17`, `T18`):
     - Síncronos: `GET /v1/imports/templates/{entity}/xlsx` (`inventory_manage`), `GET /v1/restock-orders/{orderId}/pdf` (`inventory_read`), `GET /v1/cycle-counts/{cycleCountId}/pdf` (`inventory_read`), `GET /v1/analytics/weekly-kpis/pdf` (`analytics_read`), `POST /v1/exports/labels/pdf` (`inventory_read`).
     - Asíncronos Exports (`human-only`): `POST /v1/exports`, `GET /v1/exports/{jobId}`, `GET /v1/exports/{jobId}/download` (`analytics_read` o `inventory_read` según `reportKind`).
     - Imports (`human-only` + `inventory_manage`): `POST /v1/imports`, `GET /v1/imports/{jobId}`, `POST /v1/imports/{jobId}/validate`, `POST /v1/imports/{jobId}/commit`, `GET /v1/imports/{jobId}/error-report`, `GET /v1/imports/mapping-templates`, `POST /v1/imports/mapping-templates`, `DELETE /v1/imports/mapping-templates/{templateId}`.
5. **Archivos compartidos y orden de congelación antes de trabajo en paralelo:**
   - Congelados en `T01`–`T04`: `migrations/0008_imports_exports_media_purposes.sql`, `storage.ObjectStore`, `media.Service` (`EnsureReadyMediaWithPurposesTx`, `InsertReady`) y `inventory/application/sync_defer.go` (`T14`).
   - `cmd/api/main.go` y `internal/contracts/*` se actualizan únicamente de forma secuencial al integrar vertical correspondiente (`T04`, `T10`, `T17`, `T18`).

## Dependency Order

```text
Phase 3A (Migración 0008, Storage/Media RBAC, Inventory Purpose Guard y Gotenberg):
  T01 (migración 0008 + TestSchemaIntegrityAudit tableCount=28 + docs/database-schema.md)
  T01 -> T02 (storage Get/Put/Delete streaming + mocks S3 en garage_test/service_test)
  T01, T02 -> T03 (media: import_file/export_report, PermInventoryManage, 403 presign-download, InsertReady)
  T03 -> T04 (inventory: EnsureReadyMediaWithPurposesTx + CheckMediaReady + mediaReadyAdapter)
  T05 (config GOTENBERG_* opcional + internal/platform/pdf + docker/gotenberg/Dockerfile 8.32+)  [paralelo con T01-T04]
  T04, T05 -> [C01]

Phase 3B (Exportación Excel/CSV, Plantillas .xlsx y PDFs con Gotenberg):
  T06 (go.mod excelize >= v2.11.0 + exports/domain puro: OWASP sanitize, SVG QR/Code128, enums)
  T06 -> T07 (exports/excel: StreamWriter, CSV UTF-8 BOM, plantillas inteligentes .xlsx)
  T05, T06 -> T08 (exports/pdf plantillas operativas: OC, Kardex, Conteo, KPIs/ABC + header/footer)
  T05, T06 -> T09 (exports/pdf plantillas visuales: Catálogo con fotos locales + Etiquetas QR/Code128)
  T03, T07, T08, T09 -> T10 (exports/{repo,app,http} + worker SKIP LOCKED + main.go) -> [C02]

Phase 3C (Cargas Masivas: Parser Blindado, sync_defer, Dry-Run, Error Report y Commit Idempotente):
  T11 (imports/domain puro: magic bytes, BOM/Win1252, `;`/`,`, centavos, 1900/1904, notación científica, sinónimos)
  T07, T11 -> T12 (imports/reader: streaming f.Rows(), GetWorkbookProps.Date1904, Zip Bomb limits, error_report.xlsx)
  T01 -> T13 (imports/repository: SendBatch/unnest, batch lookups ANY incluyendo batches)
  T14 (inventory & rfid: emitSyncChange/WithDeferredSyncChanges en Location/Supplier/Item/RFID *Tx)  [paralelo con T11-T13]
  T03, T12, T13 -> T15 (imports/application: Preview + Dry-Run Validate + localToday/batches/depth + error_report.xlsx)
  T14, T15 -> T16 (imports/application: Commit idempotente row_status, upsert/ExpectedVersion, chunks 200, cross-chunk locations, item_uoms)
  T15, T16 -> T17 (imports/http + worker + cmd/api/main.go + pruebas HTTP E2E reales) -> [C03]

Phase 3D (Contratos y Cierre):
  T10, T17 -> T18 (docs/api-v1.md + internal/contracts/{openapi,schemas,contracts_test} + export-contracts --check + suite completa) -> [C04]
```

## Task List

### Phase 3A: Infraestructura Media/Storage, Purpose Guard y Gotenberg v8
- [x] `T01`: Crear migración `0008_imports_exports_media_purposes.sql`, actualizar `TestSchemaIntegrityAudit` (`tableCount=28`) y documentar en `docs/database-schema.md`
- [x] `T02`: Extender `internal/platform/storage` (`GetObject`, `PutObject`, `DeleteObject`, timeouts streaming) y actualizar mocks S3
- [x] `T03`: Endurecer `internal/media` (`import_file` / `export_report`, `PermInventoryManage`, bloqueo `403` en `presign-download`, `InsertReady` / `MarkDeleted`)
- [x] `T04`: Aplicar validación por `purpose` en `Inventory` (`EnsureReadyMediaWithPurposesTx`, `CheckMediaReady`, `mediaReadyAdapter`)
- [x] `T05`: Añadir configuración opcional `GOTENBERG_*`, implementar `internal/platform/pdf` (`GotenbergClient` `20s`) y crear `docker/gotenberg/Dockerfile` (`8.32+`)

### C01: Infraestructura base, media RBAC y Gotenberg verificados
- [x] `go vet ./...`, `go build ./cmd/api` y tests de `platform/db` (`TestMigration` + `TestSchemaIntegrityAudit`), `platform/storage`, `platform/pdf`, `platform/config`, `media` e `inventory` en verde
- [x] Confirmado bloqueo RBAC `403` en `presign-download` y `409 MEDIA_NOT_CONFIRMED` ante `purpose` incorrecto
- [ ] Revisión y aprobación del usuario

### Phase 3B: Exportación Excel/CSV, Plantillas Inteligentes y PDFs de Negocio
- [x] `T06`: Añadir `excelize/v2 >= v2.11.0` e implementar `internal/exports/domain` puro (sanitización OWASP Formula Injection, enums, SVG inline QR/Code128)
- [x] `T07`: Implementar `internal/exports/excel` (`StreamWriter`, CSV UTF-8 BOM y generador de plantillas inteligentes `.xlsx`)
- [x] `T08`: Implementar plantillas `html/template` operativas para Gotenberg v8 (Orden de Reposición, Kardex, Conteo Cíclico, Reporte Ejecutivo KPIs/ABC)
- [x] `T09`: Implementar plantillas `html/template` visuales para Gotenberg v8 (Catálogo Visual con fotos locales adjuntas y Planchas de Etiquetas QR/Code128)
- [x] `T10`: Implementar `internal/exports/{repository,application,http}`, worker `FOR UPDATE SKIP LOCKED` y cableado en `cmd/api/main.go`

### C02: Exportaciones Excel/CSV y PDFs verificados
- [x] `go vet ./...`, `go build ./cmd/api` y `go test -count=1 -v ./internal/exports/...` en verde (incluyendo Formula Injection, XSS escape, RBAC `analytics_read` vs `inventory_read` y worker asíncrono)
- [ ] Revisión y aprobación del usuario

### Phase 3C: Cargas Masivas Blindadas (`Staging`, `Dry-Run`, `Commit` Idempotente)
- [x] `T11`: Implementar `internal/imports/domain` puro (*magic bytes*, BOM/Windows-1252/UTF-16, `;`/`,`/`\t`, centavos exactos, fechas 1900/1904 + `dateFormat`, notación científica, fórmulas, sinónimos y `custom_attributes` opt-in)
- [x] `T12`: Implementar `internal/imports/reader` (*streaming* `f.Rows()`, `GetWorkbookProps().Date1904`, límites Zip Bomb, `.csv` y generador `error_report.xlsx`)
- [x] `T13`: Implementar `internal/imports/repository` (`SendBatch`/`unnest`, `import_jobs`/`rows`/`mapping_templates` y batch lookups `ANY($2)` incluyendo `batches`)
- [x] `T14`: Habilitar `emitSyncChange` / `WithDeferredSyncChanges` en `LocationService`, `SupplierService`, `ItemService` y `rfid/application.Service`
- [x] `T15`: Implementar `Preview/Mapping` y `Dry-Run Validate` en `internal/imports/application` (`localToday`, `batches`, profundidad combinada `<= 64`, `row_operation_id` UUIDv7, `error_report.xlsx`)
- [x] `T16`: Implementar `Commit` idempotente en `internal/imports/application` (`row_status`, `create_only`/`upsert`, `ExpectedVersion`, `WithDeferredSyncChanges`, chunks `200`, `locations` cross-chunk, `item_uoms`, `initial_stock`)
- [x] `T17`: Implementar `internal/imports/http`, integrar worker en `cmd/api/main.go` y cubrir casos reales E2E

### C03: Cargas masivas verificadas
- [x] `go vet ./...`, `go build ./cmd/api` y `go test -count=1 -v ./internal/imports/...` en verde cubriendo todos los casos reales ES/LatAm, concurrencia sin deadlock e idempotencia de reintentos
- [ ] Revisión y aprobación del usuario

### Phase 3D: Contratos `contracts/api-v1/` y Cierre Integral
- [x] `T18`: Actualizar `docs/api-v1.md` e `internal/contracts/{openapi.go,schemas.go,contracts_test.go}`, ejecutar `go run ./cmd/export-contracts` + `--check` y validar toda la suite

### C04: Cierre Final de Fase 3 (`P-20261218-02`)
- [x] `go run ./cmd/export-contracts --check`, `go vet ./...`, `go build ./...` y `go test -count=1 -v -p 1 ./...` en verde al 100 %
- [x] `docs/api-v1.md`, `docs/database-schema.md` y `contracts/api-v1/` alineados sin deriva
- [ ] Revisión y aprobación final del usuario

## Risks and Mitigations

| Riesgo | Impacto | Mitigación |
|---|---|---|
| Deadlock AB-BA al invocar servicios maestros dentro de un chunk de `Commit` | High | `T14` difiere `sync_change_log` en `Location`/`Supplier`/`Item`/`RFID` y `T16` ejecuta cada chunk dentro de `WithDeferredSyncChanges` + `FlushDeferredSyncChanges`. |
| Bypass RBAC vía `GET /v1/media/{mediaId}/presign-download` o trampa `500` por `purpose` | High | Bloqueo `403` en `presign-download` para `import_file`/`export_report`, `PermInventoryManage` en `import_file`, descarga dedicada en `exports`/`imports` y mapeo uniforme a `409 MEDIA_NOT_CONFIRMED`. |
| Corrupción silenciosa de EAN-13 (`E+12`), fechas macOS 1904 o CSV `;` en español | High | `RawCellValue: true`, rechazo explícito de notación científica, `GetWorkbookProps().Date1904`, `dateFormat` explícito y parseo decimal exacto en centavos sin `float64`. |
| Zip Bomb / CVE-2026-59161 en `.xlsx` o SSRF/CVE-2026-42595 en Gotenberg | High | `excelize >= v2.11.0` + `f.Rows()` + `UnzipSizeLimit`/`UnzipXMLSizeLimit` + *magic bytes*; Gotenberg fijado `8.32+` sin JS, red bloqueada y fotos locales en multipart. |
| Timeout HTTP en PDFs síncronos contra `HTTP_WRITE_TIMEOUT=30s` | Medium | Timeout máximo síncrono en Gotenberg de `20s` (o extensión de deadline vía `ResponseController`); reportes pesados siempre asíncronos (`202` + Garage). |

## Decisiones Cerradas (Aprobadas)

1. **`capture_method` en carga masiva inicial (`initial_stock`):** mantener `capture_method = 'manual'` con `reason = "bulk_import:<jobId>:row_<n>"` (100 % compatible sin romper SQLite v1 del cliente `magatzem`).
2. **Límites por lote:** `25 MiB` por archivo, `2,000` filas para `initial_stock` y modo `all_or_nothing` (rechazado desde `Validate` si excede), y `25,000` filas para maestros (`locations`, `suppliers`, `items`, `item_uoms`, `rfid_tags`) en `valid_only` por chunks deterministas de `200` filas.
3. **Ejecución asíncrona (`exports` / `imports`):** worker acotado dentro de `cmd/api` con `FOR UPDATE SKIP LOCKED`, `context` desacoplado, recuperación de jobs atascados al arranque y drenaje limpio al cerrar `sigCtx`.
4. **TTL de retención en Garage y servicios externos opcionales:** ventana recomendada de `7` días para `export_report` y `30` días para `import_file` / `error_report`; tanto `GARAGE_*` como `GOTENBERG_URL` son opcionales en desarrollo (`cmd/api` arranca sin ellos devolviendo `503` con `code: "INTERNAL_ERROR"` en los endpoints dependientes), y todas las pruebas de `storage`/`media`/`pdf`/`exports`/`imports` corren contra PostgreSQL (`DATABASE_URL`) y servidores HTTP mock locales en proceso (S3 y Gotenberg).
