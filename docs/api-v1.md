# Contrato HTTP REST, Sync, Garage y RFID (`api-v1`)

**Fecha:** 2026-12-17  
**Estado:** Especificación de contrato v1  
**Servidor:** `magatzem-api` (Go 1.22+ `net/http` stdlib + PostgreSQL + Garage)  
**Referencias:** [README.md](README.md), [investigacion-inicial.md](investigacion-inicial.md), [architecture.md](architecture.md), [database-schema.md](database-schema.md).

---

## 1. Convenciones Generales del Contrato

* **Prefijo de rutas:** `/v1/...` sobre enrutado estándar `net/http` (`METHOD /v1/recurso/{id}`).
* **Formato JSON:** propiedades en `camelCase`.
* **Marcas temporales y fechas:**
  * Instantes: RFC 3339 en UTC (`"2026-12-17T22:30:00Z"`).
  * Fechas civiles (caducidad, mantenimiento): ISO `YYYY-MM-DD` (`"2027-06-30"`).
* **Identificadores y dinero:**
  * IDs: `UUIDv7` en formato string canónico.
  * Importes monetarios (`unitCost`, `unitSalePrice`, `orderingCost`, `holdingCostAnnual`): string decimal exacto con 2 decimales (`"12.50"`) acompañado de `currency` ISO-4217 (`"USD"`, `"VES"`, etc.).
* **Encabezados estándar:**
  * `Authorization: Bearer <jwt | integration_token>`
  * `X-Workspace-Id: <uuidv7>` *(obligatorio en rutas con ámbito de workspace)*
  * `X-Device-Id: <uuid>` *(recomendado en operaciones de sincronización)*
  * `Idempotency-Key: <uuidv7>` *(para mutaciones REST directas reintentables)*
* **Paginación estándar en lecturas:** query `page` (base 1) y `limit` (defecto `50`, máx. `200`), devolviendo `{ "items": [...], "total": 120, "page": 1, "limit": 50 }`.

### 1.1 Sobre Uniforme de Error y Catálogo de Códigos

Todas las respuestas `4xx` / `5xx` devuelven:

```json
{
  "error": {
    "code": "INSUFFICIENT_STOCK",
    "message": "El saldo actual en la ubicación seleccionada es insuficiente para descontar 3 unidades.",
    "details": {
      "itemId": "019b2a10-...",
      "locationId": "019b2a11-...",
      "availableQty": 1,
      "requestedDelta": -3
    },
    "requestId": "req_019b2a99..."
  }
}
```

| Código de error | HTTP | Significado |
| :--- | :--- | :--- |
| `VALIDATION_ERROR` | `400` / `422` | Payload inválido, tipos incorrectos o regla de dominio incumplida. |
| `UNAUTHORIZED` | `401` | Token ausente, expirado o revocado. |
| `FORBIDDEN_PERMISSION` | `403` | El usuario o `integration_token` carece del permiso/scope requerido. |
| `NOT_FOUND` | `404` | Recurso inexistente dentro del workspace. |
| `VERSION_CONFLICT` | `409` | `expectedVersion` no coincide con `version` actual en servidor. |
| `INSUFFICIENT_STOCK` | `409` | El movimiento dejaría saldo negativo en `stock_balances` o `batches`. |
| `EXPIRED_BATCH_BLOCKED` | `409` | Intento de uso sobre un lote vencido. |
| `QUARANTINED_BATCH_BLOCKED` | `409` | Intento de uso sobre un lote en cuarentena. |
| `BATCH_REQUIRED_FOR_POSITIVE_ADJUSTMENT` | `422` | Sobrante físico (`delta > 0`) en artículo `expirable_consumable` durante conteo cíclico; exige ingreso con lote y vencimiento. |
| `DUPLICATE_EPC` | `409` | El `epc` o `tid` ya está asignado a una etiqueta activa en el workspace. |
| `UNKNOWN_RFID_TAG` | `422` | Etiqueta RFID no registrada (en `scan-sessions` se registra como incidencia sin abortar la sesión). |
| `MEDIA_NOT_CONFIRMED` | `409` | El `mediaId` referenciado no existe o no fue confirmado en Garage (`status <> 'ready'`). |

---

## 2. Endpoints HTTP por Módulo

### 2.1 Autenticación, Workspace y Tokens de Integración

| Método y Ruta | Permiso / Scope | Propósito |
| :--- | :--- | :--- |
| `GET /v1/auth/config` | Público | Parámetros públicos OIDC de Authentik (`provider`, `issuerUrl`, `audience`, `clientId`) para el flujo PKCE del cliente. |
| `GET /v1/auth/me` | Autenticado (usuario humano) | Perfil del usuario autenticado (con aprovisionamiento JIT en `magatzem.users`) y sus workspaces activos. |
| `GET /v1/workspaces/current` | Autenticado | Contexto del workspace activo (`timeZone`, `defaultCurrency`, rol y permisos). |
| `GET /v1/workspace/members` | `owner` | Lista miembros y permisos vigentes. |
| `PUT /v1/workspace/members/{userId}/permissions` | `owner` *(online-only)* | Actualiza `inventoryRead`, `inventoryUse`, `inventoryManage`, `analyticsRead`. |
| `GET /v1/integration-tokens` | `owner` *(online-only)* | Lista tokens de integración sin exponer el secreto. |
| `POST /v1/integration-tokens` | `owner` *(online-only)* | Emite nuevo token (`scopes`: `rfid:ingest`, `inventory:read`, `inventory:use`, `inventory:manage`) devolviendo el secreto una sola vez. |
| `DELETE /v1/integration-tokens/{tokenId}` | `owner` *(online-only)* | Revoca inmediatamente un token de integración. |

---

### 2.2 Imágenes y Documentos con Garage (Presigned S3)

| Método y Ruta | Permiso | Propósito |
| :--- | :--- | :--- |
| `POST /v1/media/presign-upload` | `inventory_use` o `inventory_manage` | Registra `media_assets` en `pending_upload` y devuelve `uploadUrl` (PUT prefirmada a Garage) + `headers`. Acepta `mediaId` UUIDv7 opcional (para flujo offline). |
| `POST /v1/media/{mediaId}/confirm` | Creador + (`inventory_use` o `inventory_manage`) | Ejecuta `HeadObject` en Garage, verifica tamaño/MIME y marca el recurso como `ready`. |
| `GET /v1/media/{mediaId}/presign-download` | `inventory_read` | Emite URL GET prefirmada de corta duración para visualizar/cachear el archivo. |

**Ejemplo de `POST /v1/media/presign-upload`:**

```json
{
  "mediaId": "019b2b00-1111-7000-8000-000000000001",
  "purpose": "item_photo",
  "mimeType": "image/webp",
  "byteSize": 184320,
  "sha256": "3b9f..."
}
```

Respuesta `201 Created`:
```json
{
  "mediaId": "019b2b00-1111-7000-8000-000000000001",
  "uploadUrl": "https://garage.example.com/magatzem-media/workspaces/...?X-Amz-Algorithm=AWS4-HMAC-SHA256&...",
  "expiresAt": "2026-12-17T22:45:00Z",
  "requiredHeaders": {
    "Content-Type": "image/webp"
  }
}
```

---

### 2.3 Ubicaciones, Proveedores, Catálogo y Plantillas

| Método y Ruta | Permiso | Propósito |
| :--- | :--- | :--- |
| `GET /v1/locations` | `inventory_read` | Lista ubicaciones (con filtro `parentId`, `locationType`, `status`, o vista en árbol). |
| `GET /v1/locations/lookup` | `inventory_read` | Resuelve una ubicación por `?qrToken=...` o `?rfidEpc=...`. |
| `POST /v1/locations` | `inventory_manage` | Crea ubicación (`warehouse \| zone \| aisle \| rack \| bin`) y genera `qrToken`. |
| `PATCH /v1/locations/{locationId}` | `inventory_manage` | Edita jerarquía, rol (`pick_face`, `reserve`, etc.), coordenadas o estado con `expectedVersion`. |
| `GET /v1/suppliers` / `POST /v1/suppliers` / `PATCH /v1/suppliers/{supplierId}` | `read` / `manage` | Gestión de proveedores habituales y `avgLeadTimeDays`. |
| `GET /v1/items` | `inventory_read` | Búsqueda y filtrado por texto/SKU/código de barras, `itemKind`, `category`, `locationId`, `alertStatus`. |
| `GET /v1/items/lookup` | `inventory_read` | Búsqueda instantánea por `?barcode=...` o `?qrToken=...` (incluyendo códigos de `item_uoms`). |
| `GET /v1/items/{itemId}` | `inventory_read` | Ficha completa con saldos por ubicación, UOMs, lotes y etiquetas RFID vinculadas. |
| `POST /v1/items` / `PATCH /v1/items/{itemId}` | `inventory_manage` | Alta/edición adaptativa según `itemKind` + conversión Multi-UOM (`uoms`). |
| `POST /v1/templates/{profile}/apply` | `inventory_manage` | Aplica de forma idempotente plantillas iniciales por rubro (`general`, `hardware_store`, `grocery`, `pharmacy`, `spare_parts`, etc.). |

---

### 2.4 Movimientos Kardex, Lotes FEFO y Alertas

| Método y Ruta | Permiso | Propósito |
| :--- | :--- | :--- |
| `POST /v1/movements` | `inventory_use` *(o `manage` para ajustes/mermas)* | Registra entrada, salida rápida (`-1/+1`), transferencia entre ubicaciones, merma, devolución o cambio de estado de activo reutilizable. Aplica FEFO automático si `itemKind = expirable_consumable` y `batchId` se omite. |
| `GET /v1/items/{itemId}/movements` | `inventory_read` | Historial cronológico del Kardex inmutable (incluye `captureMethod` y `rfidTagId`). |
| `GET /v1/items/{itemId}/batches` | `inventory_read` | Lista lotes activos, en cuarentena o agotados con su banda de caducidad (`expired`, `expiring_30d`, `expiring_60d`, `expiring_90d`, `valid`). |
| `POST /v1/batches/{batchId}/quarantine` | `inventory_manage` | Pasa un lote a `quarantined` con `quarantineReason` obligatorio. |
| `POST /v1/batches/{batchId}/release` | `inventory_manage` | Libera un lote de cuarentena a `active` (si `qtyRemaining > 0` y no vencido). |
| `GET /v1/alerts/summary` | `inventory_read` | Conteo accionable para la banda superior del tablero: `outOfStockCount`, `lowStockCount`, `expiredCount`, `expiring30dCount`, `openIncidentsCount`, `pendingReviewCount`. |

---

### 2.5 Conteos Cíclicos e Incidencias Rápidas

| Método y Ruta | Permiso | Propósito |
| :--- | :--- | :--- |
| `POST /v1/cycle-counts` | `inventory_use` | Inicia una sesión de conteo rápido por `locationId` y/o `abcScope` (`all | A | B | C`). |
| `POST /v1/cycle-counts/{cycleCountId}/submit` | `inventory_use` | Envía cantidades físicas contadas; genera ajustes en Kardex en una transacción atómica y rechaza con `BATCH_REQUIRED_FOR_POSITIVE_ADJUSTMENT` si un caducable tiene sobrante sin lote. |
| `POST /v1/incidents` | `inventory_use` | Crea incidencia rápida (<10 s) en muelle o piso con `photoMediaId` opcional. |
| `GET /v1/incidents` | `inventory_read` | Lista incidencias abiertas o históricas. |
| `PATCH /v1/incidents/{incidentId}/resolve` | `inventory_manage` | Marca incidencia como `resolved` o `dismissed` con nota. |

---

### 2.6 Reposición y Recepción a Ciegas

| Método y Ruta | Permiso | Propósito |
| :--- | :--- | :--- |
| `GET /v1/restock/suggestions` | `inventory_read` | Lista artículos bajo `min_stock` agrupados por proveedor habitual, con `suggestedQty = max(parLevel - currentQty, 0)`. |
| `GET /v1/restock-orders` / `POST /v1/restock-orders` / `PUT /v1/restock-orders/{orderId}` | `inventory_manage` | Gestión de órdenes de reposición (`draft`, `sent`, `received`, `cancelled`) con `blindReceiving` (defecto `true`). |
| `POST /v1/restock-orders/{orderId}/send` | `inventory_manage` | Marca orden como `sent` y registra `orderedAt` (complementa la copia para WhatsApp/impresión en cliente). |
| `POST /v1/restock-orders/{orderId}/receive` | `inventory_use` | Confirma recepción física. Si `blindReceiving = true`, el cliente envía solo `countedQty` (o conteo escaneado) por línea; el servidor calcula `discrepancyQty = countedQty - requestedQty`, suma existencias/lotes al Kardex y puede abrir incidencia `quantity_mismatch` si hay diferencia. |

---

### 2.7 Etiquetas RFID e Ingesta Externa (`external_scan_sessions`)

| Método y Ruta | Permiso / Scope | Propósito |
| :--- | :--- | :--- |
| `POST /v1/rfid/tags` | `inventory_manage` | Registra/asigna un `epc` (+ `tid` opcional) a `item_unit`, `item_uom_pack`, `batch`, `reusable_asset` o `location`. |
| `GET /v1/rfid/tags/{epc}` | `inventory_read` / `rfid:ingest` | Consulta a qué entidad apunta un `epc` y su estado. |
| `PATCH /v1/rfid/tags/{tagId}` | `inventory_manage` | Cambia estado (`active`, `dispatched`, `detached`, `damaged`, `lost`) o reasigna con `expectedVersion`. |
| `POST /v1/rfid/scan-sessions` | `inventory_use` o `rfid:ingest` | Ingesta en lote/ráfaga desde lectores UHF/NFC o aplicaciones externas integradas. |

**Ejemplo de `POST /v1/rfid/scan-sessions` (ingesta de ráfaga desde app o arco UHF):**

```json
{
  "operationId": "019b2c10-2222-7000-8000-000000000010",
  "sourceApp": "magatzem-rfid-handheld-v1",
  "readerId": "zebra-rfd40-03",
  "antennaId": "ant-1",
  "captureMethod": "rfid_uhf",
  "direction": "out",
  "locationId": "019b2a11-0000-7000-8000-000000000001",
  "capturedAt": "2026-12-17T22:40:00Z",
  "reads": [
    { "epc": "E28011700000020A12345678", "tid": "E28011702000", "rssi": -46, "seenAt": "2026-12-17T22:39:58Z" },
    { "epc": "E28011700000020A12345678", "tid": "E28011702000", "rssi": -44, "seenAt": "2026-12-17T22:39:59Z" },
    { "epc": "E28011700000020A99999999", "rssi": -52, "seenAt": "2026-12-17T22:39:59Z" }
  ]
}
```

Respuesta `200 OK`:
```json
{
  "sessionId": "019b2c10-3333-7000-8000-000000000011",
  "status": "partial_error",
  "rawTagCount": 3,
  "deduplicatedCount": 2,
  "appliedCount": 1,
  "unknownTagCount": 1,
  "movementsCreated": [
    {
      "movementId": "019b2c10-4444-7000-8000-000000000012",
      "itemId": "019b2a10-0000-7000-8000-000000000005",
      "rfidTagId": "019b2b88-0000-7000-8000-000000000009",
      "qtyDelta": -1
    }
  ],
  "unknownTags": [
    {
      "epc": "E28011700000020A99999999",
      "incidentId": "019b2c10-5555-7000-8000-000000000013"
    }
  ]
}
```

---

### 2.8 Analítica (ABC, ROP/EOQ y 4 KPIs Semanales)

| Método y Ruta | Permiso | Propósito |
| :--- | :--- | :--- |
| `GET /v1/analytics/weekly-kpis` | `analytics_read` | Devuelve los 4 KPIs del lunes: `daysOfInventoryOnHand`, `categoryAStockoutPct`, `deadStockCount`, `deadStockValue`, `gmroi` y cobertura de datos de coste (`costCoveragePct`). |
| `GET /v1/analytics/abc` | `analytics_read` | Clasificación ABC (`80/15/5`) calculada sobre ventana configurable (`windowDays=90|180`). |
| `GET /v1/analytics/replenishment-recommendations` | `analytics_read` | Sugerencias de `recommendedMinStock` (ROP) y `recommendedOrderQty` (EOQ) comparadas con los valores configurados actuales. |

---

### 2.9 Sincronización Offline-First (`sync`)

| Método y Ruta | Permiso | Propósito |
| :--- | :--- | :--- |
| `GET /v1/sync/snapshot` | `inventory_read` | Descarga consistencia inicial `REPEATABLE READ` (13 entidades, movimientos últimos 90 días máx. 2000) + `cursor` inicial de `sync_change_log`. |
| `GET /v1/sync/changes?cursor={seq}&limit=500` | `inventory_read` | Descarga deltas incrementales (`upsert` / `delete`) desde `seq` e indica `requiresSnapshot: true` cuando el cursor cliente quedó desfasado. |
| `POST /v1/sync/operations` | según acción | Procesa lote ordenado de operaciones offline (`operationId`, `action`, `payload`) devolviendo recibo individual (`applied \| conflict \| rejected`). |
| `GET /v1/sync/stream` | `inventory_read` | Canal SSE opcional (`text/event-stream`) con soporte de `Last-Event-ID`/`?cursor=`, heartbeat (`: keepalive`), eventos `sync_changed` (`{"cursor": <seq>}`) sin payloads sensibles y cierre `event: revoked` ante revocación de permisos. |
| `POST /v1/sync/conflicts/{operationId}/resolve` | `inventory_manage` (*human-only*) | Resuelve manualmente un recibo `conflict`/`rejected` (`retry` con `replacementOperationId` opcional o `discard` + `note`) y actualiza `pendingReviewCount` en `/v1/alerts/summary`. |

**Ejemplo de `POST /v1/sync/operations`:**

```json
{
  "deviceId": "dev_win_01",
  "operations": [
    {
      "operationId": "019b2d00-0001-7000-8000-000000000001",
      "action": "RecordMovement",
      "occurredAt": "2026-12-17T22:10:00Z",
      "payload": {
        "itemId": "019b2a10-0000-7000-8000-000000000005",
        "locationId": "019b2a11-0000-7000-8000-000000000001",
        "movementKind": "usage_out",
        "captureMethod": "qr",
        "qtyDelta": -1
      }
    }
  ]
}
```

Respuesta `200 OK`:
```json
{
  "results": [
    {
      "operationId": "019b2d00-0001-7000-8000-000000000001",
      "status": "applied",
      "cursor": 1482
    }
  ]
}
```

---

## 3. Catálogo de Operaciones: Offline (`sync/operations`) vs. Online-Only

| Acción / Capacidad | Modo soportado | Permiso requerido | Regla de conflicto / notas |
| :--- | :--- | :--- | :--- |
| `CreateLocation` / `UpdateLocation` | Offline + Online | `inventory_manage` | `expectedVersion` en actualización. |
| `CreateSupplier` / `UpdateSupplier` | Offline + Online | `inventory_manage` | `expectedVersion` en actualización. |
| `CreateItem` / `UpdateItem` / `UpsertItemUom` | Offline + Online | `inventory_manage` | Si incluye `photoMediaId`, depende en outbox de confirmar la subida en Garage. |
| `ApplyStarterTemplate` | Offline + Online | `inventory_manage` | Idempotente vía `templateItemCode`. |
| `RecordMovement` (`purchase_in`, `usage_out`, `sale_out`, `transfer`, mermas, cambio de estado de activo) | Offline + Online | `inventory_use` / `manage` | Basado en `qtyDelta` + `FOR UPDATE`; si provoca saldo `< 0` responde `conflict` (`INSUFFICIENT_STOCK`). |
| `SubmitCycleCount` | Offline + Online | `inventory_use` | Bloquea sobrante sin lote en `expirable_consumable`. |
| `QuarantineBatch` / `ReleaseBatch` | Offline + Online | `inventory_manage` | `expectedVersion` en lote. |
| `CreateIncident` / `ResolveIncident` | Offline + Online | `inventory_use` / `manage` | Soporta `photoMediaId` pendiente de subida. |
| `UpsertRestockOrder` / `SendRestockOrder` / `ReceiveRestockOrder` | Offline + Online | `inventory_manage` / `use` | Soporta recepción a ciegas offline con conciliación al sincronizar. |
| `RegisterRfidTag` / `UpdateRfidTag` | Offline + Online | `inventory_manage` | Valida unicidad de `epc` / `tid` (`DUPLICATE_EPC`). |
| `IngestRfidScanSession` | Online / Middleware (`POST /v1/rfid/scan-sessions`) | `inventory_use` o `rfid:ingest` | Deduplicación de ráfagas + incidencias `unknown_rfid_tag`. |
| `SetMemberPermissions` | **Online-only** | `owner` | Aplicación RBAC inmediata en servidor (`WorkspaceRBAC`) + evento `sync_change_log` (`members`). |
| `CreateIntegrationToken` / `RevokeIntegrationToken` | **Online-only** | `owner` | Gestión de credenciales externas. |
| `ResolveEscalatedSyncConflict` | **Online-only** | `inventory_manage` | Requiere lectura viva de servidor antes de reintentar o descartar. |
