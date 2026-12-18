# Arquitectura del Sistema (`magatzem` + `magatzem-api`)

**Fecha:** 2026-12-17  
**Estado:** Especificación arquitectónica v1  
**Referencias:** [README.md](README.md), [investigacion-inicial.md](investigacion-inicial.md), [database-schema.md](database-schema.md), [api-v1.md](api-v1.md).

---

## 1. Topología de Dos Repositorios y Fronteras Duras

`magatzem` y `magatzem-api` viven en **dos repositorios separados (sin monorepo)** para mantener despliegues, ciclos de dependencias y herramientas de compilación totalmente desacoplados:

```text
+--------------------------------------------------+
| magatzem (Rust + GPUI + SQLite offline-first)    |
|  - Desktop (Win / macOS / Linux)                 |
|  - Mobile  (Android / iOS vía gpui-mobile)       |
+-------------------+----------------+-------------+
                    |                |
   HTTPS / JSON     |                | HTTPS Presigned PUT/GET
   (contracts/      |                | (Subida/descarga directa
    api-v1)         |                |  de fotos y documentos)
                    v                v
+----------------------------------+ +---------------------------+
| magatzem-api (Go stdlib net/http)| | Garage (S3-compatible)    |
|  - Hexagonal: auth, workspaces,  |-|  - Buckets de fotos de    |
|    inventory, rfid, analytics,   | |    ítems, incidencias y   |
|    media, sync, audit            | |    documentos             |
+-------------------+--------------+ +---------------------------+
                    |
                    | pgx/v5 (Transacciones ACID + FOR UPDATE)
                    v
+----------------------------------+
| PostgreSQL (Autoridad central)   |
|  - Kardex inmutable, lotes FEFO, |
|    saldos, RFID, sync_change_log |
+----------------------------------+

Canales externos:
+--------------------------------------------------+
| Apps / Lectores RFID externos (UHF / NFC)        |
|  - Autenticados vía integration_tokens           |
|  - Envían lotes a POST /v1/rfid/scan-sessions    |
+--------------------------------------------------+
```

### Fronteras duras de arquitectura

1. **Cero acceso directo a infraestructura desde el cliente:** la aplicación `magatzem` jamás posee credenciales de PostgreSQL ni claves S3 de Garage; toda operación autorizada pasa por `magatzem-api`, y los binarios multimedia viajan directamente entre cliente y Garage únicamente mediante URLs prefirmadas de corta duración.
2. **Operación *offline-first* sin bloqueos en piso:** el cliente móvil/escritorio trabaja contra su base SQLite local; una caída de Wi-Fi en el almacén nunca detiene recepciones, salidas `-1/+1`, conteos cíclicos, capturas de foto ni borradores de pedidos.
3. **Contrato único como frontera:** `magatzem-api` define y exporta `contracts/api-v1/` (OpenAPI + JSON Schemas); `magatzem` consume una copia fijada y validada por pruebas automáticas.
4. **Unificación en el Kardex:** tanto las mutaciones del cliente GPUI como las capturas provenientes de apps o portales RFID externos convergen en el mismo motor transaccional de inventario y Kardex inmutable en `magatzem-api`.

---

## 2. Arquitectura de `magatzem` (Cliente Rust + GPUI + SQLite)

Dentro del repositorio `magatzem` se organiza un **workspace Cargo modular** exclusivo para la aplicación cliente (escritorio y móvil), separando el dominio puro de la persistencia, la sincronización y las capas nativas de plataforma:

```text
magatzem/
├── Cargo.toml                  # Workspace Cargo
├── contracts/api-v1/           # Copia vendored del contrato exportado por magatzem-api
└── crates/
    ├── magatzem-core/          # Dominio puro, reglas y modelos de contrato
    ├── magatzem-storage/       # SQLite local-first, proyecciones, outbox y cola de medios
    ├── magatzem-sync/          # Cliente HTTP, pull/push, presigned uploads y conflictos
    ├── magatzem-ui/            # Vistas GPUI adaptativas (desktop/mobile) + trait HardwareBridge
    ├── magatzem-desktop/       # Binario nativo Windows / macOS / Linux
    └── magatzem-mobile/        # Adaptador gpui-mobile (staticlib/cdylib) + puentes Android/iOS
```

### 2.1 Responsabilidad de cada crate

* **`crates/magatzem-core`:**
  * Modelos tipados del dominio (`item_kind`, `counting_unit`, `movement_kind`, `capture_method`, `rfid_tags`, estados FEFO y bandas de vencimiento `expired | expiring_30d | expiring_60d | expiring_90d | valid`).
  * Reglas puras: cálculo de semáforo (`out_of_stock | low_stock | ok`), cálculo de sugerencia de reposición `max(par_level - current_qty, 0)`, formato de pedido para WhatsApp, validación de conversión Multi-UOM, reglas de conteo cíclico (bloqueo de ajuste positivo sin lote en caducables) y validación contra `contracts/api-v1/`.
  * Cero dependencias de sistema de archivos, red, SQLite o GPUI.

* **`crates/magatzem-storage`:**
  * Motor SQLite con `PRAGMA journal_mode = WAL`, `PRAGMA foreign_keys = ON`, `PRAGMA busy_timeout = 5000` y transacciones `BEGIN IMMEDIATE` en cada escritura local.
  * Separación estricta entre **vistas proyectadas aceptadas** (`*_view`, escritas únicamente por el proyector de sincronización) e **intenciones locales pendientes** (`local_intents` + `sync_outbox` + `media_cache_queue`).
  * Encadenamiento automático de `depends_on` en `sync_outbox` (p. ej. crear artículo antes de registrar su primer conteo o vincular un tag RFID) y plegado optimista en lectura mientras las operaciones esperan confirmación del servidor.

* **`crates/magatzem-sync`:**
  * Cliente HTTPS contra `magatzem-api` (pull inicial vía `GET /v1/sync/snapshot`, seguimiento incremental vía `GET /v1/sync/changes?cursor=...`, y envío en lotes vía `POST /v1/sync/operations`).
  * Gestión de subida/descarga asíncrona con **Garage** usando URLs prefirmadas y limpieza segura de caché local.
  * Manejo explícito de rechazos/conflictos (`INSUFFICIENT_STOCK`, `VERSION_CONFLICT`, permisos revocados): detiene el plegado optimista de la intención fallida y la traslada a la bandeja **«Por revisar»**.

* **`crates/magatzem-ui`:**
  * Componentes y pantallas GPUI adaptativas para escritorio y móvil optimizadas para los **4 momentos reales**:
    1. Tablero de Estado Diario (búsqueda, filtros por ubicación/naturaleza, alertas clicables y `-1/+1` en un toque).
    2. Modo Conteo Rápido por ubicación (operable 100% por teclado `Tab`/`Enter` en escritorio y por escáner/toque en móvil, con delta en vivo).
    3. Lista de Reposición por proveedor (copiar para WhatsApp, vista imprimible, envío y **recepción a ciegas**).
    4. Ficha de detalle / Kardex / Lotes FEFO / Cuarentena / Incidencia rápida con foto / Etiquetas RFID y tablero semanal de **4 KPIs** + bandeja **«Por revisar»**.
  * Reglas visuales no negociables: nunca comunicar estado solo por color (siempre texto + ícono) y usar `tabular-nums` en todas las cifras.
  * Define el trait **`HardwareBridge`** para abstraer capacidades nativas de cada plataforma: captura de foto, escáner continuo de cámara QR/barras, entrada de lector HID (teclado/Bluetooth), lectura/escritura NFC o RFID local e impresión de etiquetas.

* **`crates/magatzem-desktop`:**
  * Ejecutable nativo sobre GPUI (DirectX 11/`wgpu` en Windows, Metal en macOS, Vulkan/Wayland/X11 en Linux).
  * Implementa `HardwareBridge` para lectores de código de barras USB/Bluetooth en modo HID, selección de archivos/cámara web para fotos y exportación/impresión de listas y etiquetas QR.

* **`crates/magatzem-mobile`:**
  * Integra la capa `gpui-mobile` compilada como biblioteca nativa (`staticlib` en iOS, `cdylib` en Android) invocada desde un shell nativo mínimo.
  * **Android:** `GpuiInputActivity` + `Vulkan/OpenGL ES` vía `wgpu` + puente Kotlin (`CameraX` / ML Kit para escaneo continuo de barras/QR y captura de fotos, más `NfcAdapter` para lectura de etiquetas NFC).
  * **iOS:** `UIWindow` + `CAMetalLayer` + puente Swift (`AVFoundation` para cámara/escaneo QR y `CoreNFC` para etiquetas NFC).
  * Los escáneres de cámara usan un *platform view* nativo o overlay nativo desacoplado que devuelve el código leído a Rust vía canal asíncrono para disparar `cx.notify()`.

### 2.2 Gobernanza de dependencias GPUI

Dado que **GPUI** (y extensiones como `gpui-component` / `gpui-mobile`) continúa evolucionando en versiones pre-1.0, el `Cargo.lock` y `Cargo.toml` deben **fijar revisiones/tags exactos** y aislar los tipos de GPUI dentro de `magatzem-ui`, `magatzem-desktop` y `magatzem-mobile` (jamás filtrarlos hacia `magatzem-core` ni `magatzem-storage`).

---

## 3. Arquitectura de `magatzem-api` (Backend Go `net/http` + PostgreSQL + Garage)

El repositorio `magatzem-api` sigue una **arquitectura hexagonal modular** por componente de negocio usando la biblioteca estándar `net/http` (Go 1.22+):

```text
magatzem-api/
├── cmd/
│   ├── api/                    # Arranque HTTP server (net/http) + graceful shutdown
│   └── export-contracts/       # Exportador y verificador de contracts/api-v1/
├── contracts/api-v1/           # OpenAPI + JSON schemas autoritativos
├── migrations/                 # Migraciones SQL versionadas de PostgreSQL
└── internal/
    ├── platform/
    │   ├── config/             # Configuración tipada por entorno
    │   ├── db/                 # Pool pgx/v5, helper transaccional único, tx context
    │   ├── httputil/           # Middlewares, JSON helpers, envelope de error, slog
    │   ├── pdf/                # Cliente Gotenberg v8 (HTML-to-PDF acotado)
    │   └── storage/            # Cliente S3 (aws-sdk-go-v2) apuntando a Garage
    ├── auth/                   # JWT, refresh tokens, integration_tokens (SHA-256)
    ├── workspaces/             # Workspaces, miembros y permisos RBAC
    ├── media/                  # Registro de media_assets y presigned URLs Garage
    ├── inventory/              # Catálogo, UOM, ubicaciones, proveedores, Kardex, FEFO, conteos, órdenes
    ├── rfid/                   # Tags RFID (UHF/NFC) e ingesta de external_scan_sessions
    ├── analytics/              # Clasificación ABC, sugerencias ROP/EOQ y 4 KPIs semanales
    ├── sync/                   # Snapshot REPEATABLE READ, change_log, push batch e idempotencia
    └── audit/                  # Bitácora transversal de auditoría
```

### 3.1 Convenciones de implementación en Go

* **Enrutamiento `net/http` (Go 1.22+):** uso nativo de `http.NewServeMux()` con patrones explícitos `"METHOD /v1/.../{id}"` y una cadena limpia de middlewares (`RequestID` → `StructuredLogger(slog)` → `RecoverPanic` → `Auth` → `WorkspaceRBAC`).
* **Límites hexagonales por componente:**
  * `domain/`: entidades puras, enums, reglas de validación, cálculo FEFO, algoritmos ABC/ROP/EOQ y errores de dominio. Cero imports de `net/http` o `pgx`.
  * `application/`: casos de uso que abren **una sola transacción** (`db.WithTx` / `db.WithRepeatableReadTx`) y coordinan repositorios y auditoría.
  * `repository/`: DAOs PostgreSQL sobre `pgx/v5` usando el `Tx` recibido por contexto (sin hacer `Commit` por su cuenta) y `SELECT ... FOR UPDATE` en mutaciones concurrentes de `stock_balances` y `batches`.
  * `http/`: handlers `net/http` que decodifican DTOs, validan sintaxis, delegan a `application/` y mapean errores de dominio a códigos HTTP + sobre uniforme.

---

## 4. Almacenamiento de Imágenes y Documentos con Garage (S3-compatible)

Las fotografías de productos (Día 1), fotos de incidencias en muelle (10 segundos) y documentos adjuntos (albaranes/facturas de recepción) se almacenan en **Garage** sin hacer pasar el flujo binario por `magatzem-api`.

### 4.1 Integración S3 en `magatzem-api`

* SDK: `aws-sdk-go-v2/service/s3` con `BaseEndpoint` apuntando al nodo/clúster de Garage, región configurada y `UsePathStyle: true` (o configurable a virtual-host si se expone dominio wildcard).
* Manejo explícito de compatibilidad SigV4 para URLs prefirmadas (`PresignPutObject` / `PresignGetObject`) evitando cabeceras de checksum flexibles incompatibles si la versión de SDK/Garage lo requiere.
* Nomenclatura determinista de objetos: `workspaces/{workspace_id}/{purpose}/{yyyy}/{mm}/{media_id}.{ext}`.

### 4.2 Flujo en 3 pasos (Online) y Cola Offline en Cliente

1. **Reserva de subida:** el cliente llama a `POST /v1/media/presign-upload` indicando `purpose` (`item_photo | incident_photo | document | import_file`), `mimeType`, `byteSize` y `sha256` (opcionalmente proponiendo su `mediaId` UUIDv7 pregenerado). La API crea un registro en `media_assets` con estado `pending_upload` y devuelve `uploadUrl` (TTL corto, p. ej. 5–10 min). Los archivos `import_file` exigen `inventory_manage` y usuario humano; `export_report` es de uso exclusivo del servidor.
2. **Transferencia directa:** el cliente ejecuta `PUT` directo hacia Garage con la `uploadUrl`.
3. **Confirmación:** el cliente llama a `POST /v1/media/{mediaId}/confirm`. `magatzem-api` consulta `HeadObject` en Garage, valida existencia, tamaño y `Content-Type` y cambia el estado a `ready`.
4. **Descarga segura:** para visualizar una imagen no cacheada localmente, el cliente solicita `GET /v1/media/{mediaId}/presign-download` (o resuelve lote) y recibe una URL GET prefirmada con TTL corto, cacheando el binario en disco local para lectura offline posterior. Los activos `import_file` y `export_report` quedan bloqueados (`403`) en `presign-download` y se descargan únicamente vía `/v1/imports/{jobId}/error-report` o `/v1/exports/{jobId}/download`.

**Garantía offline en `magatzem`:** cuando el operario toma una foto sin conexión, el cliente genera localmente el `mediaId` (UUIDv7), guarda la imagen comprimida en caché local y crea el producto o incidencia referenciando ese `mediaId` en SQLite. `magatzem-sync` encola primero la subida a Garage y su confirmación en `media_assets` antes de despachar (vía `depends_on`) la operación que referencia el archivo.

---

## 5. Integración de Aplicaciones Externas y Captura RFID (UHF / NFC)

`magatzem-api` está preparado para conectarse con aplicaciones móviles compañeras, portales/arcos UHF en muelle y lectores portátiles RFID/código de barras mediante un canal dedicado:

1. **Identidad física vs. identidad de catálogo:**
   * Un código de barras identifica un **tipo de producto o empaque** (`items.barcode` / `item_uoms.barcode`).
   * Una etiqueta RFID (`rfid_tags.epc`, opcionalmente ligada a `tid` único de silicio) identifica una **instancia física concreta** en relación **N:1** con un producto, una caja máster (`item_uom_pack`), un lote (`batch`), un activo reutilizable (`reusable_asset`) o una ubicación (`location`).
2. **Autenticación de integraciones (`integration_tokens`):**
   * El administrador del workspace genera tokens con alcances acotados (`rfid:ingest`, `inventory:read`, `inventory:use`), almacenados solo como hash SHA-256 en PostgreSQL y revocables al instante.
3. **Ingesta en ráfagas y deduplicación (`POST /v1/rfid/scan-sessions`):**
   * Un arco o lector UHF suele reportar el mismo `EPC` decenas de veces durante una pasada. El cliente o middleware envía la ráfaga de lecturas bajo un `operationId` idempotente y una dirección operativa (`in | out | transfer | cycle_count`).
   * `magatzem-api` persiste la sesión en `external_scan_sessions`, deduplica eventos por `(session_id, epc)` conservando `first_seen_at`, `last_seen_at` y `read_count`, y resuelve cada `EPC` activo contra `rfid_tags`.
4. **Convergencia sin bloqueos:**
   * Cada lectura válida genera movimientos en `inventory_movements` con `capture_method = 'rfid_uhf' | 'rfid_nfc' | 'external_api'` y `rfid_tag_id` trazable, aplicando las mismas reglas FEFO, de cuarentena y no negatividad.
   * Si un `EPC` no está registrado en el catálogo, **no aborta el lote ni bloquea el muelle**: registra automáticamente una incidencia `unknown_rfid_tag` con el `unknown_epc` y reporta el detalle en la respuesta para su posterior asignación.

---

## 6. Modelo de Sincronización Offline-First y Resolución de Conflictos

El protocolo entre `magatzem` (SQLite) y `magatzem-api` (PostgreSQL) sigue un diseño **local-first por deltas idempotentes**:

1. **Lectura autoritativa y seguimiento incremental:**
   * Primer enlace o recuperación completa: `GET /v1/sync/snapshot` dentro de una transacción `REPEATABLE READ` en PostgreSQL, devolviendo el estado consistente del workspace y un `cursor` monotónico de `sync_change_log`.
   * Sincronizaciones posteriores: `GET /v1/sync/changes?cursor=...` (y opcionalmente aviso en vivo mediante `GET /v1/sync/stream` por SSE para disparar pull inmediato sin polling agresivo).
2. **Escrituras offline por deltas e idempotencia (`POST /v1/sync/operations`):**
   * Cada mutación local genera un `operationId` (UUIDv7) en `sync_outbox` y persiste una intención local en SQLite.
   * **Movimientos de stock (`usage_out`, `purchase_in`, `transfer`, mermas):** se expresan siempre como **deltas (`qtyDelta`)**, nunca como sobrescritura absoluta (`qty = 48`). De este modo, si dos almacenistas descuentan `-1` al mismo tiempo sin red, ambos deltas se aplican secuencialmente bajo `SELECT ... FOR UPDATE` en servidor sin perder ningún movimiento.
   * **Edición de metadatos (`items`, `locations`, `suppliers`, `restock_orders`):** usa control optimista mediante `expectedVersion`.
   * **Recepción y conteos:** envían sus cantidades contadas y referencias de lote con idempotencia garantizada por `sync_operation_receipts`.
3. **Política estricta de conflictos («Por revisar»):**
   * **Sin saldos negativos silenciosos:** si al llegar un consumo offline (`usage_out`) el stock remoto ya bajó y el delta causaría saldo negativo, `magatzem-api` rechaza esa operación con `INSUFFICIENT_STOCK` (`409 Conflict`).
   * **Sincronización silenciosa en el día a día:** el flujo operativo normal nunca muestra insignias técnicas de cola pendiente; únicamente las operaciones con estado `conflict` o `rejected` dejan de plegarse localmente y aparecen en la vista **«Por revisar»** para que el encargado decida (reintentar tras ingreso de stock, ajustar por conteo o descartar).
4. **Operaciones estrictamente *online-only*:**
   * Cambio de permisos de miembros del workspace.
   * Creación y revocación de `integration_tokens`.
   * Resolución administrativa definitiva de conflictos escalados cuando requiera estado en vivo del servidor.

---

## 7. Seguridad, Multi-tenant y Modelo RBAC

* **Aislamiento multi-tenant estricto:** toda consulta, lectura de snapshot/deltas, URL de Garage y movimiento de inventario está encapsulada por `workspace_id`, reforzada en PostgreSQL mediante claves foráneas compuestas `(workspace_id, id)` para impedir referencias cruzadas a nivel de base de datos.
* **Autenticación de usuarios (Authentik OIDC Resource Server):** el cliente (`magatzem`) ejecuta OAuth2 Authorization Code + PKCE contra **Authentik**; `magatzem-api` verifica los JWT firmados por Authentik mediante OIDC Discovery y cacheo de claves **JWKS** (validando `iss`, `aud`, `exp`/`nbf` y firma asimétrica), realiza aprovisionamiento Just-In-Time (JIT) en `magatzem.users` vinculando `(auth_issuer, external_subject)` y jamás gestiona contraseñas ni `refresh_tokens` locales.
* **Permisos granulares e independientes en `workspace_members`:**
  * `owner`: acceso total sobre el workspace.
  * `member`: inicia sin privilegios salvo los concedidos explícitamente por el `owner`:
    * `inventory_read`: ver tablero, artículos, ubicaciones, Kardex, lotes, alertas e incidencias.
    * `inventory_use`: registrar salidas/entradas rápidas (`-1/+1`), transferencias, incidencias rápidas, conteos cíclicos y recepciones.
    * `inventory_manage`: crear/editar/archivar catálogo, ubicaciones, proveedores, etiquetas RFID, ajustes manuales, cuarentena FEFO, plantillas iniciales y órdenes de reposición.
    * `analytics_read`: consultar el tablero semanal de 4 KPIs, clasificación ABC y recomendaciones ROP/EOQ.
  * Las aplicaciones externas se rigen por los *scopes* explícitos de su `integration_token` (`rfid:ingest`, `inventory:read`, `inventory:use`, `inventory:manage`) sin impersonar cuentas humanas.
