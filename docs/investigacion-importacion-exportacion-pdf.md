# Investigación Técnica y de Mercado: Cargas Masivas (Excel/CSV), Exportación Segura y Generación de PDFs con Gotenberg (`magatzem-api`)

**Fecha:** 2026-12-18  
**Estado:** Investigación consolidada y auditada (base para Fase 3 / [P-20261218-02-api-imports-exports-pdf](../tasks/P-20261218-02-api-imports-exports-pdf/plan.md))  
**Propósito:** Documentar con rigor técnico y operativo cómo resolver la importación masiva desde hojas de cálculo (`.xlsx` / `.csv`), la exportación segura de reportes y la generación *self-hosted* de PDFs con **Gotenberg v8**, comparando explícitamente nuestro diseño frente a **Sortly, BoxHero, CyberStockroom, Stowley, Scanlily, Orca Scan, StockFlow, Unleashed, Cleverence y Nightingale** ([investigacion-inicial.md](investigacion-inicial.md)), e integrando la auditoría técnica preventiva contra el código y esquema PostgreSQL actuales de `magatzem-api`.

---

## 1. Visión, Alcance y Vínculo con la Investigación Base

En [investigacion-inicial.md](investigacion-inicial.md) quedaron establecidos tres problemas estructurales que deciden el éxito o abandono de un WMS para PyMEs:

1. **Día 1 · Pantalla en blanco y datos sucios (§3.3 y §7.3):** Las PyMEs que migran desde Excel llegan con catálogos inconsistentes, códigos de barras mal formateados y cero tolerancia a digitalizar 500–5,000 SKUs a mano. Si la carga masiva falla silenciosamente o corrompe datos, se pierde la confianza (*Garbage In, Garbage Out*) antes de arrancar.
2. **Retorno a Excel (*Excel Fallback*, §3.3):** Cuando un gerente necesita cuadrar finanzas, enviar una lista al contador o auditar inventario fuera del sistema y no puede exportar en 1 clic a `.xlsx` / `.csv` / PDF confiable, vuelve a mantener hojas de cálculo paralelas.
3. **Los 4 Momentos Reales y el Canal Físico/WhatsApp (§6.1 y §6.3):** El pedido al proveedor requiere texto limpio para WhatsApp **y** un PDF imprimible formal; la señalización de piso y productos en el Paso 2 (§7.2) requiere etiquetas QR/barras precisas en impresora láser o térmica sin pagar licencias artificialmente bloqueadas.

> **Regla arquitectónica de `magatzem-api`:** El parseo pesado, la validación por lotes, la escritura en `.xlsx` en *streaming* y la orquestación con Gotenberg viven en el backend autoritativo Go + Garage S3, preservando siempre el Kardex *append-only*, FEFO, el bloqueo determinista y los invariantes multi-tenant.

---

## 2. Comparativa Competitiva frente a los Referentes de `investigacion-inicial.md`

### 2.1 Matriz Comparativa de Importación, Exportación y PDFs/Etiquetas

| Plataforma | Carga Masiva (Excel / CSV) | Manejo de Errores en Importación | Exportación (Excel / CSV / PDF) | Etiquetas QR / Barras | Qué adopta o mejora `magatzem` |
|---|---|---|---|---|---|
| **Sortly** | Plantillas *Basic* y *Expert* (límite ~30 MB) + asistente IA de auto-mapeo en planes superiores. Exige crear *custom fields* antes de descargar la plantilla. | Señala encabezados alterados o campos personalizados faltantes antes de confirmar. Imágenes solo vía URL pública o sync separado de Dropbox. | Exporta CSV/Excel plano (con URL de foto) **y** PDF visual con miniaturas embebidas. | QR y códigos de barras, pero plantillas/etiquetas avanzadas sufren *tier squeeze* (bloqueadas hasta planes altos). | Adoptar el **auto-mapeo tolerante** y el **PDF visual con fotos embebidas** (Gotenberg + Garage), pero **sin *tier squeeze*** y preservando Multi-UOM y lotes FEFO. |
| **BoxHero** | Plantillas separadas por entidad (**Items, Locations, Partners**) y flujo fuerte de **round-trip Excel** (exportar → editar masivo → reimportar ajustando stock con log histórico). Auto-genera SKU si falta. | Validación básica previa al commit; sensible a cambios en orden/nombres de columnas de plantilla; fotos emparejadas por nombre de archivo vs SKU. | Fuerte en grillas Excel/CSV; menos orientado a PDFs narrativos estilizados. | **BoxHero Label Designer**: referente práctico para diseñar e imprimir etiquetas PDF estándar y térmicas con datos variables sin fricción. | Adoptar plantillas claras por entidad, auto-mapeo sin fragilidad por orden de columnas, modo `upsert` explícito y un generador de planchas de etiquetas PDF vectoriales (SVG inline en Gotenberg). |
| **Orca Scan** | Altamente flexible: acepta casi cualquier CSV arbitrario mapeando columnas al vuelo hacia campos internos. | Resalta columnas sin mapear, códigos de barras duplicados y errores de formato antes de importar. | Exportación tabular ágil (Excel/CSV) orientada a reemplazar hojas de cálculo con escáner. | Generación inmediata de códigos escaneables y hojas PDF imprimibles desde el catálogo. | Adoptar su **mapeo dinámico tolerante** (sin exigir columnas en orden fijo) combinado con reglas estrictas WMS en el *dry-run*. |
| **CyberStockroom** | Importación de ítems y mapa visual de ubicaciones. | Validación estructural básica sobre ubicaciones/ítems. | Reportes de existencias/movimientos por mapa y ubicación. | Etiquetas ligadas a zonas/estantes del mapa visual. | Reforzar validación **topológica padre → hijo** (`Almacén → Zona → Pasillo → Estante → Bin`) con tope de profundidad combinado (`<= 64`). |
| **Stowley** | Foco en altas individuales/custodia con fotografía obligatoria e inventario por cliente. | Controles manuales de ficha por artículo. | Portal de clientes y reportes visuales de custodia/mudanza. | Etiquetas orientadas a bultos/cajas de custodia. | Aprovechar el apoyo visual en PDFs de catálogo e incidencias (`incident_photo` / `item_photo`) sin acoplar al flujo 3PL rígido. |
| **Scanlily** | Catalogación con mínima fricción (IA sobre foto/vídeo) y alta rápida móvil. | Validación ligera de atributos de activo. | Reportes orientados a activos/hogar/seguros más que logística rotacional. | **Códigos QR como URLs** legibles desde cámara nativa sin app instalada. | Incluir en las etiquetas PDF generadas por Gotenberg el **`qrToken` / URL canónica** de cada `item` o `location`. |
| **StockFlow** | Plantillas estándar de catálogo y niveles mínimos para alertas ROP. | Validaciones estándar de columnas obligatorias. | Reportes básicos de compras y alertas de reposición. | Etiquetas básicas de producto. | Integrar la exportación PDF directa de **Órdenes de Reposición** y **Recomendaciones ROP/EOQ** listas para compras/WhatsApp. |
| **Unleashed** | Mapeo estricto con dependencias relacionales (SKUs, proveedores, BOM, almacenes, lotes y costes). | **Rechazo estricto por lote/fila** cuando faltan maestros dependientes (proveedores, bodegas, impuestos). | Reportes comerciales, manifiestos de despacho, órdenes de compra y etiquetas GS1. | Etiquetas de cumplimiento comercial/envío y bins. | Adoptar el **rigor relacional y por lotes/costes** (sin stock inicial sin lote en caducables, Kardex obligatorio), manteniendo la UX simple de *dry-run* + reporte de errores corregible. |
| **Cleverence** | Integración orientada a *middleware* sobre ERPs pesados (SAP/Dynamics) mediante sincronización estructurada. | Reglas delegadas al ERP central. | Documentos de muelle y listas de empaque acopladas al ERP. | Impresión industrial móvil en terminales Zebra/Honeywell. | Mantener independencia total de ERPs pesados, conservando **determinismo e idempotencia total** en cargas y recibos. |
| **Nightingale** *(ref. interna)* | Plantillas iniciales idempotentes (`starter_templates`) en vez de obligar a migrar todo desde el minuto cero. | Validación en aplicación (`cycle_count`, `batches`) previniendo sobrantes sin caducidad. | Vista imprimible / PDF de reposición por proveedor complementando el texto para WhatsApp (§6.3). | Etiquetas simples sin infraestructura compleja. | Complementar `starter_templates` con importación masiva real el Día 1 y concretar el **PDF formal de Orden de Reposición** prometido en §6.3. |

### 2.2 El Vacío Competitivo que Cubre `magatzem-api`

* **Sortly y BoxHero** brillan en simplicidad visual y etiquetas, pero al importar cantidades no respaldan un **Kardex *append-only* inmutable con FEFO**, separación estricta de moneda ni conteos cíclicos bloqueados ante sobrantes sin caducidad.
* **Unleashed y los ERP clásicos** exigen rigor relacional, pero frustran la adopción el Día 1 con errores opacos y sin reporte descargable por fila listo para corregir.
* **Nuestro estándar objetivo:** **UX de mapeo tolerante estilo BoxHero/Orca Scan + *Dry-Run* descargable corregible + rigor transaccional estilo Unleashed/Nightingale + PDFs vectoriales/fotográficos *self-hosted* con Gotenberg (sin *tier squeeze*)**.

---

## 3. Taxonomía de Fallos de la Vida Real en Cargas Masivas (`.xlsx` / `.csv`)

Los siguientes ocho patrones ocurren rutinariamente en PyMEs de España y Latinoamérica cuando exportan archivos desde Excel, ERP heredados o software contable:

| # | Trampa de la vida real | Qué rompe en un importador ingenuo | Mitigación obligatoria en `magatzem-api` |
|---|---|---|---|
| **1** | **Notación científica y pérdida de ceros en identificadores** (`7591234567890` → `7.59123E+12`; SKU `00458` → `458`; lote `0012` → `12`) | Excel convierte números `>11` dígitos a flotante de 15 dígitos significativos, corrompe el dígito de control EAN-13 y elimina ceros a la izquierda. | Abrir `.xlsx` con `RawCellValue: true`. Si una celda destinada a `sku`, `barcode`, `qrToken`, `epc`, `tid`, `code` o `batchCode` llega en notación científica (`E+`) o proviene de un número con pérdida de precisión, **rechazar la fila con diagnóstico claro** en el *dry-run*. Proveer plantillas `.xlsx` propias con esas columnas formateadas como **Texto (`@`)**. |
| **2** | **CSV en configuración regional española/europea** (delimitador `;`, separador decimal `,`, miles `.`, símbolo monetario `$ 1.250,50`) | `encoding/csv` espera coma `,`, parte mal las columnas o falla al convertir `12,50` a monto monetario; `float64` introduce errores de redondeo. | Autodetectar delimitador (`,`, `;`, `\t`) evaluando consistencia de columnas en las primeras filas y permitir override en la previsualización. Parsear montos monetarios con parser decimal exacto hacia **centavos (`int64` / `*big.Int` → string `NUMERIC(12,2)`)**, aceptando formatos declarados (`dot_decimal` vs `comma_decimal`) y rechazando strings ambiguos sin adivinar silenciosamente. |
| **3** | **Encodings heredados y UTF-8 BOM** (`\xEF\xBB\xBF`, `Windows-1252 / CP-1252`, `UTF-16LE`) | El BOM convierte el primer header en `"\uFEFFsku"` rompiendo el mapeo; los exportados de Windows antiguos en `CP-1252` rompen tildes/`ñ` (`CafÃ©`, `EstanterÃ­a`). | Limpiar BOM UTF-8; validar UTF-8 estricto y, ante fallo, decodificar de forma controlada desde `UTF-16` (si hay BOM UTF-16) o `Windows-1252` (`golang.org/x/text/encoding/charmap`) registrando *warning* visible en el resumen del job. |
| **4** | **Fechas de vencimiento (`expires_at`) ambiguas o desfasadas 4 años** | (a) Excel almacena fechas como seriales numéricos (`46374`), y los libros generados en **Excel macOS clásico** usan la **época 1904**, desviando 4 años y 1 día si asumes 1900. (b) Texto `05/06/2026` es ambiguo (`DD/MM` vs `MM/DD`), crítico para FEFO sanitario. | En `.xlsx`, leer `props, err := f.GetWorkbookProps()` para comprobar `props.Date1904` y convertir seriales numéricos mediante `excelize.ExcelDateToTime(serial, use1904)` hacia `CivilDate` (`YYYY-MM-DD`). Para texto no-ISO con `/`, exigir `dateFormat` explícito (`iso`, `dmy`, `mdy`) en el mapeo y rechazar fechas ambiguas o vencidas respecto al `localToday` del workspace. |
| **5** | **Fórmulas rotas, celdas combinadas, hojas ocultas y filas `TOTAL`** | Hojas reales incluyen títulos en filas 1–3, celdas combinadas, fórmulas con `#REF!` / `#N/A` / `#DIV/0!`, hojas auxiliares ocultas y fila final `TOTAL GENERAL`. | Ignorar hojas ocultas por defecto (exponer bandera en previsualización), permitir configurar `sheetName` y `headerRow` (autodetectado en las primeras 20 filas), rechazar cualquier celda con error de fórmula (`#REF!`, `#N/A`, `#VALUE!`, `#DIV/0!`, `#NAME?`), advertir/bloquear si el rango de datos tiene **celdas combinadas** (`GetMergeCells`), descartar filas totalmente vacías y marcar explícitamente filas heurísticas de totales si faltan campos clave. |
| **6** | **Zip Bombs, XML Expansion y DoS de memoria en `.xlsx`** | Un archivo `.xlsx` malicioso de pocos KB puede descomprimir a GB de XML o declarar coordenadas de fila `999,999,999` para agotar RAM (`CVE-2026-59161` en `excelize < v2.11.0`). | Exigir `github.com/xuri/excelize/v2 >= v2.11.0`, usar **únicamente iterador en streaming `f.Rows(sheet)`** (nunca `GetRows()`), fijar `excelize.Options{UnzipSizeLimit, UnzipXMLSizeLimit, RawCellValue: true}`, acotar peso máximo (`25 MiB`) y tope de filas por lote (`25,000` maestros / `2,000` `initial_stock`), validar *magic bytes* (`PK\x03\x04` para `.xlsx`), y garantizar `defer f.Close()` para limpiar archivos temporales en disco. |
| **7** | **Violación de invariantes de dominio de `magatzem-api`** | Grabar saldo inicial directo en `stock_balances` rompería el Kardex *append-only* y GMROI/DOH; cargar `expirable_consumable` con stock inicial sin lote/vencimiento violaría FEFO; insertar ubicaciones hijas antes del padre o exceder profundidad `> 64` fallaría por FK/`CHECK`; mapear typos a `custom_attributes` escondería errores. | El catálogo maestro (`items`) no carga cantidades inline; **todo stock inicial** entra exclusivamente por la entidad **`initial_stock`** vía **`MovementService.RecordTx`** (`purchase_in`). Si `itemKind = "expirable_consumable"`, exige `batchCode`, `expiresAt >= localToday` y `locationCode` (validando también cuarentena en `batches`). Ordenar `locations` topológicamente (raíz → hijos) verificando profundidad combinada (`dbAncestorDepth + fileSubtreeDepth <= 64`). Mantener **`custom_attributes` bajo mapeo explícito**. |
| **8** | **Reintentos, duplicación y modo `create_only` vs. `upsert`** | Un doble clic o caída a mitad de un chunk en `Commit` vuelve a ejecutar filas previas generando `23505` o colisiones `expectedVersion`; sin especificar `upsert` ni clave natural no es seguro reimportar listas editadas (round-trip BoxHero). | Cada fila en *staging* pre-genera un `row_operation_id` UUIDv7 y persiste estado **`row_status`** (`pending | valid | error | committed | skipped`) y `committed_entity_id`. En `Commit`, actualizar `row_status = 'committed'` **dentro de la misma TX del chunk** y omitir filas ya marcadas en reintentos. Soportar `importMode` explícito (`create_only` vs `upsert`), resolviendo clave natural y leyendo `ExpectedVersion` bajo bloqueo dentro de la TX para `UpdateTx` (con `domain.Optional{Set: false}` en columnas no mapeadas). |

---

## 4. Arquitectura de Cargas Masivas (`internal/imports`)

### 4.1 Entidades Soportadas y Orden Canónico

Catálogo único de entidades importables:
1. `locations` *(match key en `upsert`: `code`; resolución topológica de `parentCode` contra DB ∪ archivo y entre chunks)*
2. `suppliers` *(match key en `upsert`: `name` normalizado)*
3. `items` *(match key en `upsert`: `sku` o `barcode`; sin campo inline de cantidad inicial)*
4. `item_uoms` *(match key en `upsert`: `(itemCode/itemSKU, uomCode)`, vía `ItemService.UpsertItemUOMTx`)*
5. `rfid_tags` *(match key en `upsert`: `epc`, vía `rfid/application.Service.CreateTx` / `UpdateTx`)*
6. `initial_stock` *(solo `create_only` vía `MovementService.RecordTx` con `purchase_in`; obligatorio `batchCode` + `expiresAt` si el artículo es `expirable_consumable`)*

### 4.2 Pipeline en 4 Etapas (Sin Timeouts HTTP y Orientado a Corrección)

1. **Subida directa a Garage (`POST /v1/media/presign-upload` → `PUT` S3 → `POST /v1/media/{id}/confirm`):**
   * Reutiliza Garage con `purpose = "import_file"` (`.xlsx` o `.csv`, máx. `25 MiB`, restringido exclusivamente a `inventory_manage` + actor humano).
2. **Previsualización y Mapeo (`POST /v1/imports` + `/v1/imports/mapping-templates*`):**
   * Descarga el archivo desde Garage fuera de TX, verifica *magic bytes* en `internal/imports/domain` (`PK\x03\x04` para `.xlsx`, libre de `\x00` para `.csv`), detecta hojas visibles, `headerRow`, encoding y delimitador, y propone mapeo automático mediante tabla de sinónimos ES/EN normalizada.
   * Permite guardar el mapeo en `import_mapping_templates` para proveedores recurrentes (estilo BoxHero/Orca Scan).
3. ***Staging* + *Dry-Run* (`POST /v1/imports/{jobId}/validate`):**
   * Lee el archivo completo en *streaming* (`f.Rows()` / `csv.Reader`) **sin tocar tablas operativas**.
   * Ejecuta validación en dos capas:
     * **Estructural / Intra-archivo:** tipos, rangos (`MaxInt32Qty`), monedas exactas, fechas 1900/1904 + `dateFormat`, duplicados de `sku` / `barcode` / `qrToken` / `epc` / `code` dentro del mismo archivo, ciclos en jerarquía de ubicaciones y tope de profundidad combinada `<= 64`.
     * **Contra PostgreSQL (sin N+1):** consulta por lotes (`ANY($2)`) sobre `locations`, `suppliers`, `items`, `item_uoms`, `rfid_tags` y **`batches`** (detectando lotes ya vencidos respecto al `localToday` del workspace o en cuarentena).
   * Valida reglas de capacidad: `initial_stock` y el modo `all_or_nothing` tienen tope de **`2,000` filas** en `Validate` (rechazando archivos mayores en vez de permitir validar algo que luego no podrá commitearse); el modo `valid_only` en maestros soporta hasta **`25,000` filas**.
   * Persiste filas normalizadas con `row_operation_id` UUIDv7 y `row_status` vía `SendBatch` / `unnest` sobre `db.DBTX` en `import_job_rows`. Si hay errores, genera y sube a Garage un **`error_report.xlsx`** con las filas originales fallidas + columna `error_reason` + resaltado en celdas culpables, descargable exclusivamente vía `GET /v1/imports/{jobId}/error-report` (`inventory_manage`).
4. **Commit Controlado (`POST /v1/imports/{jobId}/commit`):**
   * **`all_or_nothing`:** obligatorio en `initial_stock` y recomendado por defecto; exige `errorRows == 0` y ejecuta `<= 2,000` filas dentro de una TX única atómica.
   * **`valid_only`:** aplicable únicamente en maestros (`locations`, `suppliers`, `items`, `item_uoms`, `rfid_tags`); aplica filas válidas en chunks deterministas de **`200` filas** por `db.WithTx` ordenados (`locations` por nivel topológico; el resto por clave estable), dejando `error_report.xlsx` para reimportar solo el delta fallido.
   * En cada TX de chunk: envuelve con `invapp.WithDeferredSyncChanges` + `FlushDeferredSyncChanges` al final para evitar interbloqueos AB-BA sobre el lock asesor `mag_sync_log`, invoca los servicios existentes (`LocationService`, `SupplierService`, `ItemService`, `MovementService.RecordTx(..., manageReceipt=false)` y `rfid/application.Service`), marca `row_status = 'committed'` + `committed_entity_id` en la misma TX y emite `audit_events`.

### 4.3 Plantillas Inteligentes `.xlsx`

Exponer **`GET /v1/imports/templates/{entity}/xlsx`** *(segmento entero compatible con Go 1.22+ `http.ServeMux` y sin colisión con `/v1/imports/{jobId}/error-report`, nunca `{entity}.xlsx`)* en `internal/exports/http` (`inventory_manage`, `human-only`), sirviendo `Content-Disposition: attachment; filename="<entity>-template.xlsx"`:
* Columnas de identificadores (`sku`, `barcode`, `qr_token`, `epc`, `tid`, `location_code`, `phone`, `batch_code`) formateadas explícitamente como **Texto (`@`)**.
* Listas desplegables nativas de Excel (*Data Validation*) para enums válidos (`itemKind`, `baseUnit`, `locationType`, `locationRole`, `tagType`, `targetType`, `currency`).
* Primera fila congelada (`FreezePanes`) y fila de ejemplo clara.

---

## 5. Exportación Segura a Excel (`.xlsx`) y CSV (`internal/exports`)

* **Streaming de bajo consumo de memoria:** toda generación `.xlsx` usa **`excelize.NewStreamWriter`** y formatea montos monetarios exactamente desde centavos (`int64` / `*big.Int`, nunca `float64`) y columnas de códigos (`SKU`, `Barcode`, `EPC`) como **tipo texto**.
* **Prevención de *OWASP CSV / Formula Injection*:** cualquier cadena de texto originada por usuarios (`name`, `category`, `notes`, `reason`, `supplierName`, `maintenanceNotes`) que comience por `=`, `+`, `-`, `@`, `\t` (`0x09`) o `\r` (`0x0D`) —incluso tras espacios iniciales— se neutraliza anteponiendo comilla simple `'` al exportar a `.csv` y al escribir strings no numéricos en `.xlsx`.
* **Compatibilidad con Excel en español:** los `.csv` se emiten con **UTF-8 BOM (`\xEF\xBB\xBF`)** y delimitador configurable (`,` o `;`), evitando corrupción de `ñ` y vocales acentuadas en Windows.

---

## 6. Generación de PDFs Self-Hosted con Gotenberg v8 (`internal/platform/pdf`)

**Gotenberg v8** encapsula **Chromium headless** detrás de una API HTTP `multipart/form-data` stateless, manteniendo `magatzem-api` libre de CGO y dependencias binarias de navegador.

### 6.1 Arquitectura de Plantillas e Integración

* **Solo módulo Chromium (`POST /forms/chromium/convert/html`):** apagar explícitamente LibreOffice (`--libreoffice-disable-routes=true`).
* **Motor `html/template` de Go + SVG inline:** usar exclusivamente `html/template` (escape XSS automático) y generar códigos **QR y Code 128** como **`<svg>` vectoriales inline** en Go para máxima nitidez en impresora térmica o láser.
* **Fotos embebidas localmente:** para **Catálogo Visual con Fotos** (estilo Sortly) o PDFs de incidencias, `magatzem-api` descarga las imágenes desde Garage (fuera de TX, con límite de tamaño y MIME permitido) y las adjunta en el **mismo `multipart/form-data`** junto a `index.html` usando referencias relativas (`src="img_01.webp"`). Chromium jamás toca la red.

### 6.2 Hardening de Seguridad y Estabilidad en Producción (Gotenberg v8)

| Riesgo en Gotenberg | Solución obligatoria en despliegue y cliente Go |
|---|---|
| **SSRF / Path Traversal `/tmp/` (`file:///etc/passwd`, red interna, CVE-2026-42595)** | 1. Fijar imagen parcheada explícita (**`gotenberg/gotenberg:8.32`+**, evitando el tag flotante `:8`).<br>2. `--chromium-disable-javascript=true`.<br>3. `--chromium-deny-private-ips=true` + `--chromium-deny-public-ips=true` + banderas separadas `--chromium-deny-list` (validadas en test contra el contenedor fijado).<br>4. Red Docker interna sin exposición pública del puerto `3000`. |
| **Fugas de memoria en Chromium y saturación / colisión con `HTTP_WRITE_TIMEOUT=30s`** | 1. `--chromium-restart-after=500` y `--chromium-max-queue-size=20` (`429` rápido bajo saturación).<br>2. En peticiones síncronas dentro de `magatzem-api`, usar timeout estricto de **`20s`** (inferior a `HTTP_WRITE_TIMEOUT=30s` de `.env.example`, o extender deadline vía `http.NewResponseController(w).SetWriteDeadline`) + semáforo acotado (3–4 renders simultáneos). |
| **Trampas de CSS de impresión (`header.html` / `footer.html` y fuentes)** | 1. Chromium asigna **`font-size: 0` por defecto** a `header.html`/`footer.html` y los aísla del CSS de `index.html`: incluir estilos inline explícitos, definir `marginTop`/`marginBottom` en el multipart y usar `.pageNumber`/`.totalPages`.<br>2. Activar `printBackground="true"` y `preferCssPageSize="true"` (`@page` + `thead { display: table-header-group; }` + `tabular-nums`).<br>3. Construir imagen derivada mínima con fuentes locales (`Inter` / `Noto Sans` / `DejaVu Sans`). |

### 6.3 Flujo Síncrono vs. Asíncrono y Endpoints

* **Descarga directa (síncrona, máx. ~20 págs, timeout Gotenberg `20s`):**
  * `GET /v1/imports/templates/{entity}/xlsx` (`inventory_manage`)
  * `GET /v1/restock-orders/{orderId}/pdf` (`inventory_read`)
  * `GET /v1/cycle-counts/{cycleCountId}/pdf` (`inventory_read`)
  * `GET /v1/analytics/weekly-kpis/pdf` (`analytics_read`)
  * `POST /v1/exports/labels/pdf` (`inventory_read`, planchas QR/Code128 por lista de `itemIds`/`locationIds`)
* **Asíncrona con respaldo en Garage S3 (`POST /v1/exports` → `202 Accepted` → worker en proceso con `FOR UPDATE SKIP LOCKED` → `GET /v1/exports/{jobId}` / `GET /v1/exports/{jobId}/download`):**
  * Kardex multi-mes (`.xlsx`/`.csv`/`.pdf`), Inventario + Lotes FEFO (`.xlsx`/`.csv`/`.pdf`), Catálogo Visual con fotos (`.pdf`), Clasificación ABC y Recomendaciones ROP/EOQ (`.xlsx`/`.csv`/`.pdf`).
  * RBAC estricto en creación y descarga: reportes analíticos (`weekly_kpis`, `abc_classification`, `replenishment`) exigen `analytics_read`; reportes operativos exigen `inventory_read`. Todos requieren actor humano.

---

## 7. Auditoría Técnica contra el Esquema y Código Actual de `magatzem-api`

Antes de cerrar el diseño, se auditó cada pieza contra `migrations/0001..0007` y los paquetes Go reales de `magatzem-api`. Se identificaron **15 brechas concretas** ya resueltas en el diseño del plan [`P-20261218-02-api-imports-exports-pdf`](../tasks/P-20261218-02-api-imports-exports-pdf/plan.md):

| # | Inconsistencia / Falla crítica detectada | Evidencia exacta en el repositorio | Corrección aplicada al diseño y plan |
|---|---|---|---|
| **1** | **Go 1.22+ `ServeMux` entra en `panic` con `{entity}.xlsx` o rutas 4-segmentos ambiguas** | `cmd/api/main.go` usa `http.ServeMux` de Go 1.22+ y `TestOpenAPIRoutesMatchLiveServeMux` (`internal/contracts/contracts_test.go:337-347`) exige que cada wildcard `{name}` abarque un segmento completo sin ambigüedad con `/v1/imports/{jobId}/error-report`. | Usar **`GET /v1/imports/templates/{entity}/xlsx`** con `Content-Disposition: attachment; filename="<entity>-template.xlsx"` asignada a `internal/exports/http`. |
| **2** | **Deadlock AB-BA (`40P01`) en chunks si los servicios maestros no difieren `sync_change_log`** | Solo `MovementService`, `IncidentService`, `CycleCountService`, `RestockService` y `AlertTemplateService` usan `emitSyncChange`/`WithDeferredSyncChanges` (`sync_defer.go`). `LocationService`, `SupplierService`, `ItemService` y `rfid/application.Service` llaman directamente a `AppendSyncChange` (que toma `pg_advisory_xact_lock('mag_sync_log', ws)` desde la fila 1 del chunk antes de bloquear filas 2..N). | Añadir tarea prerrequisito (**`T14`**) para migrar `LocationService`, `SupplierService`, `ItemService` y `rfid/application.Service` a `emitSyncChange`, y envolver cada chunk de `Commit` (`T16`) en `invapp.WithDeferredSyncChanges` + `FlushDeferredSyncChanges`. |
| **3** | **Falsa idempotencia de retry y vacío de `manageReceipt` / `upsert` / `ExpectedVersion`** | Los `*Tx` maestros (`LocationService`, `SupplierService`, `ItemService`, `rfid/application.Service`) no aceptan `operation_id`, y todos los `UpdateTx` exigen `ExpectedVersion >= 1`. Además `MovementService.RecordTx` solo crea recibos en `sync_operation_receipts` si `manageReceipt = true`. | Persistir `row_status` (`committed`) y `committed_entity_id` en `import_job_rows` **dentro de la misma TX del chunk** para omitir filas ya aplicadas en reintentos; usar `manageReceipt = false` en `initial_stock` (sin inflar `sync_operation_receipts`); definir `importMode` (`create_only`/`upsert`), claves naturales, lectura bloqueada de `ExpectedVersion` y `domain.Optional{Set: false}`. |
| **4** | **Símbolo inexistente `Use1904DateTime` en `excelize/v2`** | La API oficial de `qax-os/excelize/v2` expone `props, err := f.GetWorkbookProps()` y `props.Date1904 (*bool)`. | Usar `f.GetWorkbookProps().Date1904` en toda la documentación, lector `.xlsx` y pruebas (`T12`). |
| **5** | **`db.DBTX` no define `CopyFrom`** | `internal/platform/db/tx.go:16-21` expone únicamente `Exec`, `Query`, `QueryRow` y `SendBatch`. | Implementar la carga batch de `import_job_rows` con `SendBatch` o `INSERT ... unnest(...)` sobre `db.DBTX` (`T13`). |
| **6** | **`TestSchemaIntegrityAudit` hardcodea `tableCount != 24` y fallaría en `0008`** | `internal/platform/db/migrations_0003_test.go:193-221` verifica `tableCount != 24` y `expectedMigrations` hasta `0006`. | Incluir `internal/platform/db/migrations_0003_test.go` explícitamente en `T01` actualizando `tableCount` a `28` (y añadiendo `0007`/`0008` a `expectedMigrations`). |
| **7** | **Escalación RBAC en `import_file`, trampa `500` en `mediaReadyAdapter` y falta de `InsertReady`** | (a) `media` permite `inventory_use` en `presign-upload`/`confirm`; (b) `presign-download` acepta `inventory_read` o scope `inventory:read`; (c) `cmd/api/main.go:219-229` solo traduce `mediadomain.ErrMediaNotConfirmed` (devolver `mediadomain.ErrValidation` provocaría **`500 INTERNAL_ERROR`** en `invhttp`); (d) `media/repository` solo tiene `InsertPending`/`MarkReady`. | Exigir `PermInventoryManage` para `import_file` y rechazar `export_report` (`400`) en `presign-upload`/`confirm`; devolver `403 FORBIDDEN_PERMISSION` determinista en `presign-download` para `import_file`/`export_report`; devolver `mediadomain.ErrMediaNotConfirmed` (`409`) desde `EnsureReadyMediaWithPurposesTx` y `inventory/repository.CheckMediaReady`; agregar `InsertReady` + compensación `DeleteObject`/`MarkDeleted` en `media`. |
| **8** | **Código de error `SERVICE_UNAVAILABLE` inexistente y acoplamiento de `MediaPurpose` en schemas** | `httputil/errors.go` y `contracts/error_codes.go` no tienen `SERVICE_UNAVAILABLE` (todos los `503` usan `INTERNAL_ERROR`); `schemas.go:808` ata `PresignUploadRequest.purpose` a `MediaPurpose`; `contracts_test.go` fija `opCount` y longitud 3 de `MediaPurpose`. | Reutilizar `503` + `code: "INTERNAL_ERROR"`; separar `ClientUploadMediaPurpose` de `MediaPurpose` en `contracts/schemas.go`; incluir `contracts_test.go` en `T18`. |
| **9** | **Inconsistencia entre tope `25,000`, `all_or_nothing` (`<= 2,000`) y nombres de entidad** | Un `initial_stock` de 5,000 filas habría pasado `Validate` para luego ser imposible en `Commit`. Además coexistían `initial_stock` / `stock_initial` y un `initialQty` inline en `items`. | Estandarizar `locations`, `suppliers`, `items`, `item_uoms`, `rfid_tags`, `initial_stock`; exigir tope de `2,000` filas ya en `Validate` para `initial_stock` / `all_or_nothing`; eliminar `initialQty` inline de `items`. |
| **10** | **Colisión `HTTP_WRITE_TIMEOUT=30s` con Gotenberg y ausencia de diseño de worker asíncrono** | `cmd/api/main.go:185` y `.env.example:9` fijan `HTTP_WRITE_TIMEOUT=30s` igual que `--api-timeout=30s` de Gotenberg, y faltaba especificar `FOR UPDATE SKIP LOCKED`, contexto desacoplado y drenaje con `sigCtx`. | Fijar timeout síncrono Gotenberg en `20s` (o extender deadline con `http.NewResponseController(w).SetWriteDeadline`) y especificar worker `FOR UPDATE SKIP LOCKED`, recuperación de jobs atascados al arranque y cierre limpio con `sigCtx`. |
| **11** | **Faltaban validaciones batch en `Dry-Run` (`batches`, `localToday`, profundidad `locations`, `item_uoms`)** | `MovementService.RecordTx` rechaza `expiresAt < localToday` y lotes `quarantined`; `locations` exige profundidad `<= 64` (`catalog.go:40`); `rfid_tags` (`batch`) e `item_uoms` requerían lookups y mapeo en `Commit`. | Añadir lookup batch de `batches` (`T13`), validar `localToday`, cuarentena y profundidad combinada `dbAncestorDepth + fileSubtreeDepth <= 64` en `Validate` (`T15`), y resolución cross-chunk de `parentCode` + `ItemService.UpsertItemUOMTx` en `Commit` (`T16`). |
| **12** | **Pinning de Gotenberg v8 y regex de `--chromium-deny-list`** | Tag flotante `:8` puede exponer CVE-2026-42595 (`/tmp/` traversal) y una sola cadena con `,` + lookahead `(?!...)` es frágil entre versiones menores. | Fijar tag parcheado **`gotenberg/gotenberg:8.32`+**, usar banderas repetidas o `CHROMIUM_DENY_LIST` verificadas + `--chromium-deny-private-ips=true` + `--chromium-deny-public-ips=true` + `--chromium-disable-javascript=true`. |
| **13** | **Ambigüedad de propietario para verificación de *magic bytes*** | Mezclar verificación de *magic bytes* en `Confirm` obligaría a `media.Confirm` a leer prefijos S3 por `Range`, complicando el contrato `HeadObject`-only actual. | Centralizar la validación de *magic bytes* (`PK\x03\x04` / libre de `\x00`) en `internal/imports/domain` ejecutada inmediatamente tras `storage.GetObject` en `Create`/`Validate` (manteniendo `media.Confirm` solo con `HeadObject`). |
| **14** | **Compatibilidad `ck_mag_mov_cap`, `ck_mag_mov_op_v7`, `magatzem_runtime` y actor humano** | `ck_mag_mov_cap` limita valores compatibles con SQLite cliente `magatzem`; `ck_mag_mov_op_v7` exige UUIDv7 real; nuevas tablas necesitan `GRANT ... TO magatzem_runtime` y `created_by_user_id NOT NULL`. | Usar `capture_method = 'manual'` + `reason = "bulk_import:<jobId>:row_<n>"`; persistir `row_operation_id` UUIDv7 real en staging; otorgar `GRANT` explícito en `0008`; rechazar `integration_token` con `403`. |
| **15** | **Nombre real del servicio RFID (`rfid/application.Service`) y mocking de `DELETE` en Garage tests** | No existe `RFIDService` (el tipo real es `rfid/application.Service`), y `startMockGarageServer` (`internal/media/application/service_test.go:52-93`) aún no maneja HTTP `DELETE`. | Usar `rfid/application.Service` en todo el plan y actualizar `startMockGarageServer` + `garage_test.go` en `T02`. |

---

## 8. Fuentes y Referencias

### Fuentes Internas del Proyecto
* Investigación base de producto, los 4 momentos y comparativa general: [investigacion-inicial.md](investigacion-inicial.md)
* Arquitectura hexagonal, fronteras de repositorio y Garage S3: [architecture.md](architecture.md)
* Esquema físico PostgreSQL, Kardex *append-only* y analítica: [database-schema.md](database-schema.md)
* Contrato REST `/v1` y catálogo de operaciones Sync: [api-v1.md](api-v1.md)
* Roadmap de fases futuras: [roadmap.md](roadmap.md)

### Referencias Técnicas y de Mercado Verificadas
* **Gotenberg v8 Documentation (Chromium module, seguridad `--chromium-deny-list`, `--chromium-disable-javascript`, `--chromium-deny-private-ips`, `--chromium-max-queue-size`, `--chromium-restart-after`, headers/footers):** https://gotenberg.dev/docs/routes#html-file-into-pdf-route y https://gotenberg.dev/docs/configuration
* **Excelize (`github.com/xuri/excelize/v2` ≥ `v2.11.0`, `Rows()`, `StreamWriter`, `Options.UnzipSizeLimit` / `UnzipXMLSizeLimit`, `RawCellValue`, `GetWorkbookProps().Date1904`, `ExcelDateToTime`, y mitigación CVE-2026-59161):** https://xuri.me/excelize/ y https://pkg.go.dev/github.com/xuri/excelize/v2
* **OWASP CSV Injection / Formula Injection:** https://owasp.org/www-community/attacks/CSV_Injection
* **Referentes de importación/etiquetado/PDF analizados:** Sortly (*Bulk Import*, *AI Bulk Import*, *PDF Visual Export* — `sortly.com`), BoxHero (*Excel Upload*, *BoxHero Label Designer* — `boxhero.io`), Orca Scan (`orcascan.com`) y Unleashed (`unleashedsoftware.com`).
