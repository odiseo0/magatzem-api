# Esquema Físico de Base de Datos (PostgreSQL + SQLite)

**Fecha:** 2026-12-17  
**Estado:** Diseño físico v1  
**Referencias:** [README.md](README.md), [investigacion-inicial.md](investigacion-inicial.md), [architecture.md](architecture.md), [api-v1.md](api-v1.md).

---

## 1. Convenciones Físicas en PostgreSQL

El servidor (`magatzem-api`) utiliza **PostgreSQL 16+** bajo el esquema dedicado `magatzem` con las siguientes convenciones obligatorias:

1. **Identificadores `UUIDv7`:** toda clave primaria (`id`) es `uuid` generada con UUIDv7 (ordenable cronológicamente) y validada por `CHECK` de versión 7 y variante RFC 9562.
2. **Aislamiento multi-tenant por `workspace_id`:** toda entidad de dominio incluye `workspace_id uuid NOT NULL`, `UNIQUE (workspace_id, id)` y claves foráneas compuestas `(workspace_id, <fk_id>)` hacia sus tablas padre para impedir fugas entre workspaces a nivel de motor SQL.
3. **Integridad temporal y numérica:**
   * Marcas temporales en `timestamptz` UTC con `CHECK (isfinite(<col>))` y `updated_at >= created_at`.
   * Fechas civiles de caducidad/mantenimiento en `date` con `CHECK (isfinite(<col>))`.
   * Cantidades físicas base en `integer` no negativo (`>= 0`); factores de conversión Multi-UOM en `integer > 0`.
   * Importes monetarios opcionales (`last_unit_cost`, `last_sale_price`, `unit_cost`, `unit_sale_price`, `ordering_cost`, `holding_cost_annual`) en `numeric(12, 2) >= 0` siempre acompañados de `currency text` coherente (`(importe IS NULL AND currency IS NULL)` o ambos informados).
4. **Concurrencia y bloqueo:**
   * Toda tabla mutable de catálogo, ubicación, lote, tag u orden incluye `version integer NOT NULL DEFAULT 1 CHECK (version >= 1)`.
   * Las mutaciones sobre `stock_balances` y `batches` adquieren `SELECT ... FOR UPDATE` dentro de una única transacción ACID.
5. **Kardex inmutable:** sobre `inventory_movements`, el rol de aplicación (`magatzem_runtime`) recibe únicamente `SELECT, INSERT` y un trigger impide `UPDATE` y `DELETE`.
6. **Nombres de restricciones:** `ck_mag_*` ($\le 63$ caracteres), `uq_mag_*` e `ix_mag_*`.

---

## 2. Tablas Físicas en PostgreSQL (`magatzem`)

### 2.1 Identidad, Workspaces e Integraciones

1. **`users`**
   * Propósito: identidad local aprovisionada Just-In-Time (JIT) desde **Authentik (OIDC)** sin almacenar contraseñas locales requeridas.
   * Columnas: `id` (`uuid` PK UUIDv7), `auth_issuer` (`text` opcional), `external_subject` (`text` opcional), `email` (`text` NOT NULL, `CHECK (btrim(email) <> '')`), `password_hash` (`text` opcional, `CHECK (password_hash IS NULL OR btrim(password_hash) <> '')`), `full_name` (`text` NOT NULL, `CHECK (btrim(full_name) <> '')`), `status` (`text` NOT NULL DEFAULT `'active'`, `CHECK (status IN ('active', 'disabled'))`), `created_at` (`timestamptz` NOT NULL), `updated_at` (`timestamptz` NOT NULL), `version` (`integer` NOT NULL DEFAULT `1`).
   * Regla `ck_mag_users_oidc_pair`: `(auth_issuer IS NULL AND external_subject IS NULL)` o ambos informados (`IS NOT NULL` y sin espacios vacíos, reforzado en `0006_users_oidc_pair_strict.sql`).
   * Índices: `uq_mag_users_email` sobre `(lower(btrim(email)))`, `uq_mag_users_oidc_sub` único parcial sobre `(auth_issuer, external_subject) WHERE auth_issuer IS NOT NULL AND external_subject IS NOT NULL`.
   * *(Nota: la tabla `refresh_tokens` creada inicialmente en `0001` se elimina en la migración aditiva `0005_authentik_oidc_identity.sql`, delegando la gestión de sesiones y refresh tokens a Authentik).*

2. **`workspaces`**
   * Columnas: `id` (`uuid` PK UUIDv7), `name` (`text` NOT NULL, `CHECK (btrim(name) <> '')`), `time_zone` (`text` NOT NULL DEFAULT `'UTC'`), `default_currency` (`text` NOT NULL DEFAULT `'USD'`, `CHECK (default_currency ~ '^[A-Z]{3}$')`), `status` (`text` NOT NULL DEFAULT `'active'`, `CHECK (status IN ('active', 'archived'))`), `created_at`, `updated_at`, `version`.

3. **`workspace_members`**
   * Columnas: `id` (`uuid` PK UUIDv7), `workspace_id` (`uuid` NOT NULL, FK a `workspaces`, `RESTRICT`), `user_id` (`uuid` NOT NULL, FK a `users`, `RESTRICT`), `role` (`text` NOT NULL, `CHECK (role IN ('owner', 'member'))`), `inventory_read` (`text` NOT NULL DEFAULT `'none'`, `CHECK (inventory_read IN ('none', 'granted'))`), `inventory_use` (`text` NOT NULL DEFAULT `'none'`, `CHECK (inventory_use IN ('none', 'granted'))`), `inventory_manage` (`text` NOT NULL DEFAULT `'none'`, `CHECK (inventory_manage IN ('none', 'granted'))`), `analytics_read` (`text` NOT NULL DEFAULT `'none'`, `CHECK (analytics_read IN ('none', 'granted'))`), `status` (`text` NOT NULL DEFAULT `'active'`, `CHECK (status IN ('active', 'revoked'))`), `created_at`, `updated_at`, `version`.
   * Regla `ck_mag_members_owner_all`: si `role = 'owner'`, los cuatro permisos deben ser `'granted'`.
   * Claves/índices: `UNIQUE (workspace_id, id)`, `UNIQUE (workspace_id, user_id)`.

4. **`integration_tokens`**
   * Propósito: credenciales dedicadas para aplicaciones móviles compañeras, lectores o portales RFID externos.
   * Columnas: `id` (`uuid` PK UUIDv7), `workspace_id` (`uuid` NOT NULL, FK a `workspaces`, `RESTRICT`), `name` (`text` NOT NULL, `CHECK (btrim(name) <> '')`), `token_prefix` (`text` NOT NULL), `token_hash` (`text` NOT NULL, SHA-256 hex), `scopes` (`text[]` NOT NULL, `CHECK (cardinality(scopes) >= 1 AND scopes <@ ARRAY['rfid:ingest','inventory:read','inventory:use','inventory:manage']::text[])`), `status` (`text` NOT NULL DEFAULT `'active'`, `CHECK (status IN ('active', 'revoked'))`), `expires_at` (`timestamptz` opcional), `last_used_at` (`timestamptz` opcional), `created_by_user_id` (`uuid` NOT NULL, FK a `users`), `created_at`, `updated_at`.
   * Claves/índices: `UNIQUE (workspace_id, id)`, `UNIQUE (token_hash)`.

---

### 2.2 Almacenamiento de Medios (Garage S3)

5. **`media_assets`**
   * Columnas: `id` (`uuid` PK UUIDv7), `workspace_id` (`uuid` NOT NULL, FK a `workspaces`, `RESTRICT`), `bucket` (`text` NOT NULL), `object_key` (`text` NOT NULL), `purpose` (`text` NOT NULL, `CHECK (purpose IN ('item_photo', 'incident_photo', 'document', 'import_file', 'export_report'))`, ampliado en `0008`), `mime_type` (`text` NOT NULL, `CHECK (btrim(mime_type) <> '')`), `byte_size` (`bigint` NOT NULL, `CHECK (byte_size > 0)`), `sha256` (`text` opcional, `CHECK (sha256 IS NULL OR sha256 ~ '^[0-9a-f]{64}$')`), `status` (`text` NOT NULL DEFAULT `'pending_upload'`, `CHECK (status IN ('pending_upload', 'ready', 'deleted'))`), `created_by_user_id` (`uuid` NOT NULL, FK a `users`), `confirmed_at` (`timestamptz` opcional), `created_at`, `updated_at`.
   * Claves/índices: `UNIQUE (workspace_id, id)`, `UNIQUE (bucket, object_key)`, índice `ix_mag_media_status` sobre `(workspace_id, status, created_at DESC)`.
   * Política recomendada de retención TTL en Garage para futuros workers de purga: `7` días para `export_report` (reportes generados por `/v1/exports`) y `30` días para `import_file` y reportes de error (`error_report.xlsx` almacenado como `export_report` asociado a `import_jobs.error_report_media_id`).

---

### 2.3 Estructura Física, Proveedores y Catálogo

7. **`locations`**
   * Propósito: jerarquía espacial multi-nivel (`Almacén → Zona → Pasillo → Estante → Bin`) con soporte de QR, RFID/NFC y coordenadas opcionales para mapa visual.
   * Columnas: `id` (`uuid` PK UUIDv7), `workspace_id` (`uuid` NOT NULL, FK a `workspaces`), `parent_id` (`uuid` opcional, FK compuesta `(workspace_id, parent_id)` a `locations(workspace_id, id)`, `RESTRICT`, `CHECK (parent_id IS NULL OR parent_id <> id)`), `name` (`text` NOT NULL, `CHECK (btrim(name) <> '')`), `code` (`text` NOT NULL, `CHECK (btrim(code) <> '')`), `location_type` (`text` NOT NULL, `CHECK (location_type IN ('warehouse', 'zone', 'aisle', 'rack', 'bin'))`), `location_role` (`text` NOT NULL DEFAULT `'reserve'`, `CHECK (location_role IN ('pick_face', 'reserve', 'dock', 'quarantine', 'transit'))`), `qr_token` (`text` NOT NULL, `CHECK (btrim(qr_token) <> '')`), `rfid_epc` (`text` opcional, `CHECK (rfid_epc IS NULL OR btrim(rfid_epc) <> '')`), `map_x` (`numeric(8, 2)` opcional), `map_y` (`numeric(8, 2)` opcional), `status` (`text` NOT NULL DEFAULT `'active'`, `CHECK (status IN ('active', 'inactive'))`), `created_at`, `updated_at`, `version`.
   * Claves/índices: `UNIQUE (workspace_id, id)`, `uq_mag_loc_code` sobre `(workspace_id, lower(btrim(code)))`, `uq_mag_loc_qr` sobre `(workspace_id, qr_token)`, índice único parcial `uq_mag_loc_rfid_epc` sobre `(workspace_id, upper(btrim(rfid_epc))) WHERE rfid_epc IS NOT NULL`, `ix_mag_loc_parent` sobre `(workspace_id, parent_id, status)`.

8. **`suppliers`**
   * Columnas: `id` (`uuid` PK UUIDv7), `workspace_id` (`uuid` NOT NULL, FK a `workspaces`), `name` (`text` NOT NULL, `CHECK (btrim(name) <> '')`), `phone_code` (`text` opcional), `phone` (`text` opcional, `CHECK (phone IS NULL OR btrim(phone) <> '')`), `email` (`text` opcional, `CHECK (email IS NULL OR btrim(email) <> '')`), `avg_lead_time_days` (`integer` opcional, `CHECK (avg_lead_time_days IS NULL OR avg_lead_time_days >= 0)`), `notes` (`text` opcional), `status` (`text` NOT NULL DEFAULT `'active'`, `CHECK (status IN ('active', 'inactive'))`), `created_at`, `updated_at`, `version`.
   * Claves/índices: `UNIQUE (workspace_id, id)`, `uq_mag_sup_name` sobre `(workspace_id, lower(btrim(name)))`.

9. **`items`**
   * Propósito: ficha maestra adaptativa según `item_kind`.
   * Columnas:
     * Identidad: `id` (`uuid` PK UUIDv7), `workspace_id` (`uuid` NOT NULL, FK a `workspaces`), `sku` (`text` opcional), `barcode` (`text` opcional), `qr_token` (`text` NOT NULL), `name` (`text` NOT NULL, `CHECK (btrim(name) <> '')`), `photo_media_id` (`uuid` opcional, FK compuesta `(workspace_id, photo_media_id)` a `media_assets`), `template_item_code` (`text` opcional).
     * Naturaleza y atributos: `item_kind` (`text` NOT NULL, `CHECK (item_kind IN ('consumable', 'expirable_consumable', 'reusable_asset'))`), `category` (`text` NOT NULL, `CHECK (btrim(category) <> '')`), `custom_attributes` (`jsonb` NOT NULL DEFAULT `'{}'::jsonb`, `CHECK (jsonb_typeof(custom_attributes) = 'object')`).
     * Unidades y reposición: `base_unit` (`text` NOT NULL, `CHECK (base_unit IN ('unit', 'box', 'pack', 'bottle', 'roll', 'set', 'kit', 'tray'))`), `pack_size_note` (`text` opcional), `min_stock` (`integer` NOT NULL DEFAULT `0`, `CHECK (min_stock >= 0)`), `par_level` (`integer` NOT NULL DEFAULT `0`, `CHECK (par_level >= min_stock)`), `safety_stock_days` (`integer` NOT NULL DEFAULT `0`, `CHECK (safety_stock_days >= 0)`), `ordering_cost` (`numeric(12, 2)` opcional, `CHECK (ordering_cost IS NULL OR ordering_cost >= 0)`), `holding_cost_annual` (`numeric(12, 2)` opcional, `CHECK (holding_cost_annual IS NULL OR holding_cost_annual > 0)`), `preferred_supplier_id` (`uuid` opcional, FK compuesta a `suppliers`), `default_location_id` (`uuid` opcional, FK compuesta a `locations`).
     * Activos reutilizables (`reusable_asset`): `asset_status` (`text` opcional, `CHECK ((item_kind = 'reusable_asset' AND asset_status IN ('operational', 'maintenance', 'damaged', 'retired', 'in_sterilization')) OR (item_kind <> 'reusable_asset' AND asset_status IS NULL))`), `maintenance_notes` (`text` opcional, `CHECK (maintenance_notes IS NULL OR item_kind = 'reusable_asset')`), `next_maintenance_date` (`date` opcional, `CHECK (next_maintenance_date IS NULL OR item_kind = 'reusable_asset')`).
     * Referencia económica opcional: `last_unit_cost` (`numeric(12, 2)` opcional), `last_sale_price` (`numeric(12, 2)` opcional), `currency` (`text` opcional, coherente cuando exista cualquier importe y `>= 0`).
     * Ciclo de vida: `notes` (`text` opcional), `status` (`text` NOT NULL DEFAULT `'active'`, `CHECK (status IN ('active', 'inactive'))`), `created_at`, `updated_at`, `version`.
   * Claves/índices: `UNIQUE (workspace_id, id)`, `uq_mag_items_qr` sobre `(workspace_id, qr_token)`, índices parciales `uq_mag_items_sku` `(workspace_id, lower(btrim(sku))) WHERE sku IS NOT NULL`, `uq_mag_items_barcode` `(workspace_id, barcode) WHERE barcode IS NOT NULL`, `uq_mag_items_tpl` `(workspace_id, template_item_code) WHERE template_item_code IS NOT NULL`, `ix_mag_items_status` `(workspace_id, status, item_kind)`.

10. **`item_uoms`**
    * Propósito: conversiones Multi-UOM (compra por caja máster/palé, almacenaje y despacho en unidad base).
    * Columnas: `id` (`uuid` PK UUIDv7), `workspace_id` (`uuid` NOT NULL), `item_id` (`uuid` NOT NULL, FK compuesta a `items`), `uom_code` (`text` NOT NULL), `uom_label` (`text` NOT NULL), `factor_to_base` (`integer` NOT NULL, `CHECK (factor_to_base > 0)`), `barcode` (`text` opcional), `usage_role` (`text` NOT NULL, `CHECK (usage_role IN ('purchase', 'storage', 'dispatch'))`), `created_at`, `updated_at`, `version`.
    * Claves/índices: `UNIQUE (workspace_id, id)`, `UNIQUE (workspace_id, item_id, id)`, índice único `uq_mag_uoms_item_code` sobre `(workspace_id, item_id, lower(btrim(uom_code)))`, índice único parcial `uq_mag_item_uoms_barcode` sobre `(workspace_id, barcode) WHERE barcode IS NOT NULL`.

---

### 2.4 Existencias por Ubicación, Lotes FEFO y Etiquetas RFID

11. **`stock_balances`**
    * Propósito: saldo físico actual por `(item_id, location_id)` derivado transaccionalmente de los movimientos del Kardex (soporta *pick face* vs. reserva y transferencias).
    * Columnas: `workspace_id` (`uuid` NOT NULL), `item_id` (`uuid` NOT NULL, FK compuesta a `items`), `location_id` (`uuid` NOT NULL, FK compuesta a `locations`), `qty_on_hand` (`integer` NOT NULL DEFAULT `0`, `CHECK (qty_on_hand >= 0)`), `updated_at` (`timestamptz` NOT NULL).
    * Claves/índices: `PRIMARY KEY (workspace_id, item_id, location_id)`, índice `ix_mag_bal_location` sobre `(workspace_id, location_id, item_id)`.

12. **`batches`** *(exclusivo para `expirable_consumable`)*
    * Columnas: `id` (`uuid` PK UUIDv7), `workspace_id` (`uuid` NOT NULL), `item_id` (`uuid` NOT NULL, FK compuesta a `items`), `location_id` (`uuid` NOT NULL, FK compuesta a `locations`), `batch_code` (`text` NOT NULL, `CHECK (btrim(batch_code) <> '')`), `expires_at` (`date` finito NOT NULL), `qty_remaining` (`integer` NOT NULL DEFAULT `0`, `CHECK (qty_remaining >= 0)`), `status` (`text` NOT NULL DEFAULT `'active'`, `CHECK ((status = 'depleted' AND qty_remaining = 0) OR (status = 'active' AND qty_remaining > 0) OR (status = 'quarantined'))`), `quarantine_reason` (`text` opcional, obligatorio cuando `status = 'quarantined'`, `CHECK (quarantine_reason IS NULL OR btrim(quarantine_reason) <> '')`), `created_at`, `updated_at`, `version`.
    * Claves/índices: `UNIQUE (workspace_id, id)`, `UNIQUE (workspace_id, item_id, id)`, `UNIQUE (workspace_id, item_id, location_id, id)`, `UNIQUE (workspace_id, item_id, location_id, batch_code, expires_at)`, índice FEFO `ix_mag_batches_fefo` sobre `(workspace_id, item_id, status, expires_at, id)`.

13. **`rfid_tags`**
    * Propósito: registro de etiquetas RFID (UHF/NFC) asignadas a instancias físicas (relación N:1 frente a catálogo/lote/ubicación).
    * Columnas: `id` (`uuid` PK UUIDv7), `workspace_id` (`uuid` NOT NULL, FK a `workspaces`), `epc` (`text` NOT NULL, `CHECK (btrim(epc) <> '')`), `tid` (`text` opcional, `CHECK (tid IS NULL OR btrim(tid) <> '')`), `tag_type` (`text` NOT NULL, `CHECK (tag_type IN ('uhf', 'nfc'))`), `target_type` (`text` NOT NULL, `CHECK (target_type IN ('item_unit', 'item_uom_pack', 'batch', 'reusable_asset', 'location'))`), `item_id` (`uuid` opcional, FK compuesta a `items`), `item_uom_id` (`uuid` opcional, FK compuesta `(workspace_id, item_id, item_uom_id)` a `item_uoms`), `batch_id` (`uuid` opcional, FK compuesta `(workspace_id, item_id, batch_id)` a `batches`), `location_id` (`uuid` opcional, FK compuesta a `locations`), `status` (`text` NOT NULL DEFAULT `'active'`, `CHECK (status IN ('active', 'dispatched', 'detached', 'damaged', 'lost'))`), `assigned_at` (`timestamptz` NOT NULL), `last_seen_at` (`timestamptz` opcional), `created_at`, `updated_at`, `version`.
    * Reglas `ck_mag_rfid_target`:
      * `target_type = 'item_unit'` o `'reusable_asset'` $\rightarrow$ `item_id IS NOT NULL AND batch_id IS NULL AND item_uom_id IS NULL`.
      * `target_type = 'item_uom_pack'` $\rightarrow$ `item_id IS NOT NULL AND item_uom_id IS NOT NULL`.
      * `target_type = 'batch'` $\rightarrow$ `item_id IS NOT NULL AND batch_id IS NOT NULL`.
      * `target_type = 'location'` $\rightarrow$ `location_id IS NOT NULL AND item_id IS NULL`.
    * Claves/índices: `UNIQUE (workspace_id, id)`, `uq_mag_rfid_epc` sobre `(workspace_id, upper(btrim(epc)))`, índice parcial `uq_mag_rfid_tid` sobre `(workspace_id, upper(btrim(tid))) WHERE tid IS NOT NULL`, `ix_mag_rfid_item` sobre `(workspace_id, item_id, status)`.

---

### 2.5 Kardex Inmutable

14. **`inventory_movements`** *(append-only; sin `UPDATE` ni `DELETE`)*
    * Columnas: `id` (`uuid` PK UUIDv7), `workspace_id` (`uuid` NOT NULL, FK a `workspaces`), `item_id` (`uuid` NOT NULL, FK compuesta a `items`), `location_id` (`uuid` NOT NULL, FK compuesta a `locations`), `target_location_id` (`uuid` opcional, FK compuesta a `locations`, obligatorio y distinto de `location_id` solo en `transfer_out`/`transfer_in`), `batch_id` (`uuid` opcional, FK compuesta `(workspace_id, item_id, location_id, batch_id)` a `batches`), `rfid_tag_id` (`uuid` opcional, FK compuesta a `rfid_tags`), `restock_order_id` (`uuid` opcional, FK compuesta a `restock_orders`), `cycle_count_id` (`uuid` opcional, FK compuesta a `cycle_counts`), `scan_session_id` (`uuid` opcional, FK compuesta a `external_scan_sessions`), `movement_kind` (`text` NOT NULL, `CHECK (movement_kind IN ('purchase_in', 'usage_out', 'sale_out', 'transfer_out', 'transfer_in', 'cycle_count_adjustment', 'waste_expired', 'waste_damaged', 'shrinkage', 'return_in', 'asset_status_change'))`), `capture_method` (`text` NOT NULL DEFAULT `'manual'`, `CHECK (capture_method IN ('manual', 'barcode', 'qr', 'rfid_uhf', 'rfid_nfc', 'external_api'))`), `qty_delta` (`integer` NOT NULL, signo coherente: `> 0` en entradas, `< 0` en salidas/mermas, `<> 0` en ajuste cíclico y `= 0` en `asset_status_change`), `qty_before` (`integer` NOT NULL, `CHECK (qty_before >= 0)`), `qty_after` (`integer` NOT NULL, `CHECK (qty_after >= 0 AND qty_after = qty_before + qty_delta)`), `unit_cost` (`numeric(12, 2)` opcional, `CHECK (unit_cost IS NULL OR unit_cost >= 0)`), `unit_sale_price` (`numeric(12, 2)` opcional, `CHECK (unit_sale_price IS NULL OR unit_sale_price >= 0)`), `currency` (`text` opcional), `reason` (`text` opcional, `CHECK (reason IS NULL OR btrim(reason) <> '')`), `actor_user_id` (`uuid` opcional, FK a `users`), `integration_token_id` (`uuid` opcional, FK compuesta a `integration_tokens`, `CHECK (actor_user_id IS NOT NULL OR integration_token_id IS NOT NULL)`), `operation_id` (`uuid` opcional), `occurred_at` (`timestamptz` finito NOT NULL), `created_at` (`timestamptz` finito NOT NULL DEFAULT `CURRENT_TIMESTAMP`).
    * Índices: `UNIQUE (workspace_id, id)`, `ix_mag_mov_item` sobre `(workspace_id, item_id, occurred_at DESC, id)`, `ix_mag_mov_analytics` sobre `(workspace_id, movement_kind, occurred_at DESC)`, `uq_mag_mov_op_sub` parcial sobre `(workspace_id, operation_id, item_id, location_id, movement_kind, COALESCE(batch_id, '00000000-0000-0000-0000-000000000000'::uuid), COALESCE(rfid_tag_id, '00000000-0000-0000-0000-000000000000'::uuid)) WHERE operation_id IS NOT NULL` (migración `0007`).

---

### 2.6 Operaciones: Reposición, Recepción a Ciegas, Conteo Cíclico, Incidencias e Ingesta RFID

15. **`restock_orders`**
    * Columnas: `id` (`uuid` PK UUIDv7), `workspace_id` (`uuid` NOT NULL, FK a `workspaces`), `supplier_id` (`uuid` opcional, FK compuesta a `suppliers`), `status` (`text` NOT NULL DEFAULT `'draft'`, `CHECK (status IN ('draft', 'sent', 'receiving', 'received', 'cancelled'))`), `blind_receiving` (`boolean` NOT NULL DEFAULT `true`), `notes` (`text` opcional), `ordered_at` (`timestamptz` opcional), `received_at` (`timestamptz` opcional), `created_by_user_id` (`uuid` NOT NULL, FK a `users`), `created_at`, `updated_at`, `version`.
    * Claves/índices: `UNIQUE (workspace_id, id)`, `ix_mag_orders_status` sobre `(workspace_id, status, created_at DESC, id)`.

16. **`restock_order_items`**
    * Columnas: `id` (`uuid` PK UUIDv7), `workspace_id` (`uuid` NOT NULL), `order_id` (`uuid` NOT NULL, FK compuesta a `restock_orders`), `item_id` (`uuid` NOT NULL, FK compuesta a `items`), `destination_location_id` (`uuid` opcional, FK compuesta a `locations`), `requested_qty` (`integer` NOT NULL, `CHECK (requested_qty > 0)`), `counted_qty` (`integer` opcional, `CHECK (counted_qty IS NULL OR counted_qty >= 0)`), `received_qty` (`integer` NOT NULL DEFAULT `0`, `CHECK (received_qty >= 0)`), `discrepancy_qty` (`integer` opcional), `unit_cost` (`numeric(12, 2)` opcional), `currency` (`text` opcional), `batch_code` (`text` opcional), `expires_at` (`date` opcional).
    * Claves: `UNIQUE (workspace_id, id)`, `UNIQUE (order_id, item_id)`.

17. **`cycle_counts` y `cycle_count_lines`**
    * `cycle_counts`: `id` (`uuid` PK UUIDv7), `workspace_id` (`uuid` NOT NULL), `location_id` (`uuid` opcional, FK compuesta a `locations`), `abc_scope` (`text` NOT NULL DEFAULT `'all'`, `CHECK (abc_scope IN ('all', 'A', 'B', 'C'))`), `status` (`text` NOT NULL DEFAULT `'in_progress'`, `CHECK (status IN ('in_progress', 'completed', 'cancelled'))`), `started_by_user_id` (`uuid` NOT NULL, FK a `users`), `completed_at` (`timestamptz` opcional), `created_at`, `updated_at`, `version`. `UNIQUE (workspace_id, id)`.
    * `cycle_count_lines`: `id` (`uuid` PK UUIDv7), `workspace_id` (`uuid` NOT NULL), `cycle_count_id` (`uuid` NOT NULL, FK compuesta a `cycle_counts`), `item_id` (`uuid` NOT NULL, FK compuesta a `items`), `location_id` (`uuid` NOT NULL, FK compuesta a `locations`), `system_qty_snapshot` (`integer` NOT NULL, `CHECK (system_qty_snapshot >= 0)`), `counted_qty` (`integer` NOT NULL, `CHECK (counted_qty >= 0)`), `delta` (`integer` NOT NULL), `resolution` (`text` NOT NULL, `CHECK (resolution IN ('unchanged', 'adjusted', 'pending_batch_intake', 'incident'))`). `UNIQUE (cycle_count_id, item_id, location_id)`.

18. **`incidents`**
    * Propósito: captura en <10 s de incidencias en muelle o estantería (incluyendo etiquetas RFID sin asignar) sin bloquear el flujo físico.
    * Columnas: `id` (`uuid` PK UUIDv7), `workspace_id` (`uuid` NOT NULL, FK a `workspaces`), `incident_type` (`text` NOT NULL, `CHECK (incident_type IN ('damaged', 'missing_barcode', 'unlisted_item', 'quantity_mismatch', 'expired', 'unknown_rfid_tag'))`), `item_id` (`uuid` opcional, FK compuesta a `items`), `location_id` (`uuid` opcional, FK compuesta a `locations`), `restock_order_id` (`uuid` opcional, FK compuesta a `restock_orders`), `batch_id` (`uuid` opcional, FK compuesta a `batches`), `scan_session_id` (`uuid` opcional, FK compuesta a `external_scan_sessions`), `unknown_epc` (`text` opcional), `photo_media_id` (`uuid` opcional, FK compuesta a `media_assets`), `notes` (`text` opcional), `status` (`text` NOT NULL DEFAULT `'open'`, `CHECK (status IN ('open', 'resolved', 'dismissed'))`), `actor_user_id` (`uuid` opcional, FK a `users`), `resolved_by_user_id` (`uuid` opcional, FK a `users`), `created_at`, `resolved_at` (`timestamptz` opcional).
    * Claves/índices: `UNIQUE (workspace_id, id)`, `ix_mag_incidents_open` sobre `(workspace_id, status, created_at DESC)`.

19. **`external_scan_sessions` y `external_scan_events`**
    * `external_scan_sessions`: `id` (`uuid` PK UUIDv7), `workspace_id` (`uuid` NOT NULL), `source_app` (`text` NOT NULL, `CHECK (btrim(source_app) <> '')`), `reader_id` (`text` NOT NULL, `CHECK (btrim(reader_id) <> '')`), `antenna_id` (`text` opcional), `capture_method` (`text` NOT NULL, `CHECK (capture_method IN ('rfid_uhf', 'rfid_nfc', 'barcode', 'qr', 'external_api'))`), `direction` (`text` NOT NULL, `CHECK (direction IN ('in', 'out', 'transfer', 'cycle_count'))`), `location_id` (`uuid` NOT NULL, FK compuesta a `locations`), `target_location_id` (`uuid` opcional, FK compuesta a `locations`), `raw_tag_count` (`integer` NOT NULL, `CHECK (raw_tag_count >= 0)`), `deduplicated_count` (`integer` NOT NULL, `CHECK (deduplicated_count >= 0 AND deduplicated_count <= raw_tag_count)`), `unknown_tag_count` (`integer` NOT NULL DEFAULT `0`, `CHECK (unknown_tag_count >= 0 AND unknown_tag_count <= deduplicated_count)`), `status` (`text` NOT NULL, `CHECK (status IN ('received', 'processed', 'partial_error'))`), `integration_token_id` (`uuid` opcional, FK compuesta a `integration_tokens`), `operation_id` (`uuid` NOT NULL), `captured_at` (`timestamptz` finito NOT NULL), `processed_at` (`timestamptz` finito NOT NULL). `UNIQUE (workspace_id, id)`, `UNIQUE (workspace_id, operation_id)`.
    * `external_scan_events`: `id` (`uuid` PK UUIDv7), `workspace_id` (`uuid` NOT NULL), `session_id` (`uuid` NOT NULL, FK compuesta a `external_scan_sessions`), `epc` (`text` NOT NULL), `tid` (`text` opcional), `rfid_tag_id` (`uuid` opcional, FK compuesta a `rfid_tags`), `rssi` (`smallint` opcional), `first_seen_at` (`timestamptz` NOT NULL), `last_seen_at` (`timestamptz` NOT NULL), `read_count` (`integer` NOT NULL DEFAULT `1`, `CHECK (read_count >= 1)`), `resolution` (`text` NOT NULL, `CHECK (resolution IN ('applied', 'unknown_tag', 'rejected'))`), `error_code` (`text` opcional). `uq_mag_ese_sess_epc` único sobre `(workspace_id, session_id, upper(btrim(epc)))`.

---

### 2.7 Sincronización y Auditoría

20. **`sync_change_log`** *(append-only para `magatzem_runtime`: solo `SELECT, INSERT`)*
    * Columnas: `seq` (`bigserial` PK), `workspace_id` (`uuid` NOT NULL, FK a `workspaces`), `audience` (`text` NOT NULL DEFAULT `'inventory'`, `CHECK (audience IN ('inventory', 'members'))`), `entity_type` (`text` NOT NULL), `entity_id` (`uuid` NOT NULL), `change_kind` (`text` NOT NULL, `CHECK (change_kind IN ('upsert', 'delete'))`), `payload_json` (`jsonb` NOT NULL), `occurred_at` (`timestamptz` NOT NULL DEFAULT `CURRENT_TIMESTAMP`).
    * Índices: `ix_mag_sync_cursor` sobre `(workspace_id, audience, seq)`.

21. **`sync_operation_receipts`**
    * Propósito: registro de idempotencia, trazabilidad y resolución de conflictos escalados de cada `operation_id` procesado en `POST /v1/sync/operations`.
    * Columnas: `workspace_id` (`uuid` NOT NULL, FK a `workspaces`), `operation_id` (`uuid` NOT NULL), `action` (`text` NOT NULL), `status` (`text` NOT NULL, `CHECK (status IN ('applied', 'conflict', 'rejected'))`), `error_code` (`text` opcional), `response_json` (`jsonb` NOT NULL), `created_at` (`timestamptz` NOT NULL DEFAULT `CURRENT_TIMESTAMP`), y columnas añadidas en `0007` para resolución *online-only*: `resolved_at` (`timestamptz` opcional), `resolution_kind` (`text` opcional, `'retry' | 'discard'`), `resolution_note` (`text` opcional), `resolved_by_user_id` (`uuid` opcional, FK a `users`), `replacement_operation_id` (`uuid` opcional UUIDv7).
    * Claves/índices: `PRIMARY KEY (workspace_id, operation_id)`, índice parcial `ix_mag_sor_unresolved` sobre `(workspace_id, created_at DESC) WHERE status IN ('conflict', 'rejected') AND resolved_at IS NULL`.

22. **`audit_events`** *(append-only para `magatzem_runtime`: solo `SELECT, INSERT`)*
    * Columnas: `id` (`uuid` PK UUIDv7), `workspace_id` (`uuid` NOT NULL, FK a `workspaces`), `actor_user_id` (`uuid` opcional, FK a `users`), `integration_token_id` (`uuid` opcional, FK compuesta a `integration_tokens`), `event_type` (`text` NOT NULL), `entity_type` (`text` NOT NULL), `entity_id` (`uuid` opcional), `metadata_json` (`jsonb` NOT NULL DEFAULT `'{}'::jsonb`), `occurred_at` (`timestamptz` NOT NULL DEFAULT `CURRENT_TIMESTAMP`).
    * Índices: `ix_mag_audit_ws` sobre `(workspace_id, occurred_at DESC, id)`.

---

### 2.8 Cargas Masivas y Exportaciones Asíncronas (`0008`)

23. **`import_jobs`**
    * Propósito: ciclo de vida de trabajos de importación masiva `.xlsx`/`.csv` (`uploaded` → `previewed` → `validated` → `committing` → `completed` / `completed_with_errors` / `failed`).
    * Columnas: `id` (`uuid` PK UUIDv7), `workspace_id` (`uuid` NOT NULL, FK a `workspaces`), `entity_kind` (`text` NOT NULL, `CHECK (entity_kind IN ('locations', 'suppliers', 'items', 'item_uoms', 'rfid_tags', 'initial_stock'))`), `source_media_id` (`uuid` NOT NULL, FK compuesta a `media_assets`), `error_report_media_id` (`uuid` opcional, FK compuesta a `media_assets`), `file_format` (`'xlsx' | 'csv'`), `sheet_name`, `header_row` (`1..20`), `encoding_used` (`'utf-8' | 'windows-1252' | 'utf-16le' | 'utf-16be'`), `delimiter_used` (`',' | ';' | '\t'`), `import_mode` (`'create_only' | 'upsert'`), `commit_policy` (`'all_or_nothing' | 'valid_only'`), `date_format` (`'iso' | 'dmy' | 'mdy'`), `decimal_format` (`'dot_decimal' | 'comma_decimal'`), `mapping_json` (`jsonb`), `preview_json` (`jsonb`), `warnings_json` (`jsonb`), `status`, contadores (`total_rows`, `valid_rows`, `error_rows`, `committed_rows`, `skipped_rows`), `error_summary`, `created_by_user_id` (`uuid` NOT NULL, FK a `users`), `started_at`, `finished_at`, `created_at`, `updated_at`.
    * Regla `ck_mag_ij_init_rules`: cuando `entity_kind = 'initial_stock'`, exige `import_mode = 'create_only'` y `commit_policy = 'all_or_nothing'`.
    * Claves/índices: `UNIQUE (workspace_id, id)`, `ix_mag_ij_ws_created`, índice parcial `ix_mag_ij_committing` sobre `(created_at ASC, id) WHERE status = 'committing'`.

24. **`import_job_rows`**
    * Propósito: filas normalizadas en *staging* tras `Dry-Run` con idempotencia real por fila y chunk.
    * Columnas: `id` (`uuid` PK UUIDv7), `workspace_id` (`uuid` NOT NULL), `import_job_id` (`uuid` NOT NULL, FK compuesta a `import_jobs` con `ON DELETE CASCADE`), `row_number` (`integer >= 1`), `row_operation_id` (`uuid` NOT NULL UUIDv7), `row_status` (`'pending' | 'valid' | 'error' | 'committed' | 'skipped'`), `natural_key` (`text` opcional), `raw_json` (`jsonb`), `normalized_json` (`jsonb` opcional), `errors_json` (`jsonb` array), `committed_entity_id` (`uuid` opcional UUIDv7), `created_at`, `updated_at`.
    * Claves/índices: `UNIQUE (workspace_id, id)`, `UNIQUE (workspace_id, import_job_id, row_number)`, `UNIQUE (workspace_id, import_job_id, row_operation_id)`, `ix_mag_ijr_job_status`.

25. **`import_mapping_templates`**
    * Propósito: plantillas reutilizables de mapeo de columnas por proveedor o formato recurrente.
    * Columnas: `id` (`uuid` PK UUIDv7), `workspace_id` (`uuid` NOT NULL), `entity_kind`, `name` (`text` NOT NULL), `mapping_json` (`jsonb`), `options_json` (`jsonb`), `created_by_user_id` (`uuid` NOT NULL, FK a `users`), `created_at`, `updated_at`.
    * Claves/índices: `UNIQUE (workspace_id, id)`, `uq_mag_imt_ws_ent_name` sobre `(workspace_id, entity_kind, lower(btrim(name)))`.

26. **`export_jobs`**
    * Propósito: trabajos asíncronos de exportación `.xlsx`/`.csv`/`.pdf` procesados mediante `FOR UPDATE SKIP LOCKED` y respaldados en Garage S3.
    * Columnas: `id` (`uuid` PK UUIDv7), `workspace_id` (`uuid` NOT NULL), `report_kind` (`'inventory_stock' | 'kardex_movements' | 'catalog_visual' | 'abc_classification' | 'replenishment' | 'weekly_kpis'`), `format` (`'xlsx' | 'csv' | 'pdf'`), `params_json` (`jsonb`), `status` (`'queued' | 'running' | 'completed' | 'failed'`), `result_media_id` (`uuid` opcional, FK compuesta a `media_assets`), `row_count`, `error_message`, `created_by_user_id` (`uuid` NOT NULL, FK a `users`), `started_at`, `finished_at`, `expires_at` (`timestamptz` opcional, TTL recomendado `7` días), `created_at`, `updated_at`.
    * Claves/índices: `UNIQUE (workspace_id, id)`, `ix_mag_ej_ws_created`, índice parcial `ix_mag_ej_queue` sobre `(created_at ASC, id) WHERE status IN ('queued', 'running')`.

---

## 3. Derivación Analítica (ABC, ROP/EOQ y 4 KPIs Semanales)

El módulo `analytics` deriva las métricas sobre PostgreSQL sin exigir tablas manuales redundantes:

| Métrica | Fuente de datos en PostgreSQL | Regla de cálculo |
| :--- | :--- | :--- |
| **Clasificación ABC (80/15/5)** | `inventory_movements` (`usage_out`, `sale_out`) + `items` (últimos 90–180 días). | Valor por SKU = $\sum |\text{qty\_delta}| \times \text{coalesce}(\text{unit\_sale\_price}, \text{unit\_cost}, \text{last\_sale\_price}, \text{last\_unit\_cost}, 0)$. Orden descendente y cortes acumulados en `80%` (`A`), `95%` (`B`), `100%` (`C`). |
| **ROP sugerido** | `inventory_movements` + `suppliers.avg_lead_time_days` + `items.safety_stock_days`. | $\text{Consumo Diario Promedio} \times (\text{lead\_time} + \text{safety\_stock\_days})$. Se compara frente a `items.min_stock` como recomendación. |
| **EOQ sugerido** | Demanda anual proyectada $D$ desde `inventory_movements` + `items.ordering_cost` ($S$) + `items.holding_cost_annual` ($H$). | $\sqrt{\frac{2 \cdot D \cdot S}{H}}$ (solo cuando $S$ y $H$ están informados). |
| **DOH (Días de Inventario)** | `stock_balances` $\times$ `last_unit_cost` vs. coste diario de salidas (`usage_out`/`sale_out`) en los últimos 30–90 días. | $\frac{\text{Valor del Inventario Promedio}}{\text{Coste de Ventas Diario}}$. |
| **% Stockout Categoría A** | SKUs clasificados `A` con suma de `stock_balances.qty_on_hand <= min_stock` (o `= 0`). | $\frac{\text{SKUs A agotados o en quiebre}}{\text{Total SKUs A}} \times 100$ (meta `< 5%`). |
| **Stock Muerto (`> 90d`)** | Artículos `active` con `qty_on_hand > 0` sin movimientos de salida/compra en los últimos 90 días. | Conteo de SKUs y suma de valor inmovilizado (`qty_on_hand * last_unit_cost`). |
| **GMROI** | Movimientos de salida con precio y coste (`unit_sale_price`, `unit_cost`) + valor promedio de inventario. | $\frac{\text{Margen Bruto Total}}{\text{Coste Promedio del Inventario}}$. |

---

## 4. Esquema SQLite Local (`magatzem` cliente *offline-first*)

El crate `magatzem-storage` mantiene una base SQLite por workspace/dispositivo en modo:
```sql
PRAGMA journal_mode = WAL;
PRAGMA foreign_keys = ON;
PRAGMA synchronous = NORMAL;
PRAGMA busy_timeout = 5000;
```
Todas las mutaciones locales ejecutan `BEGIN IMMEDIATE ... COMMIT` garantizando persistencia ante caídas o reinicios.

### 4.1 Tablas Proyectadas Aceptadas (`*_view`)
Escritas exclusivamente por el proyector de sincronización (`magatzem-sync`) al aplicar snapshot y deltas:
* `workspace_context_view` (`workspace_id`, `name`, `time_zone`, `default_currency`, `role`, `permissions_json`)
* `locations_view`
* `suppliers_view`
* `items_view`
* `item_uoms_view`
* `stock_balances_view`
* `batches_view`
* `rfid_tags_view`
* `movements_view` *(ventana reciente + caché paginada)*
* `restock_orders_view` y `restock_order_items_view`
* `cycle_counts_view`
* `incidents_view`

### 4.2 Tablas de Estado Local, Outbox y Medios (`magatzem`)

1. **`sync_state`**
   * `workspace_id TEXT PRIMARY KEY`, `last_cursor INTEGER NOT NULL DEFAULT 0`, `last_snapshot_at TEXT`, `last_sync_at TEXT`.

2. **`sync_outbox`**
   * `operation_id TEXT PRIMARY KEY` (UUIDv7), `action TEXT NOT NULL`, `entity_type TEXT NOT NULL`, `entity_id TEXT NOT NULL`, `payload_json TEXT NOT NULL`, `depends_on_json TEXT NOT NULL DEFAULT '[]'` (lista de hasta 8 `operation_id` previos sobre la entidad o sus referencias, p. ej. `media_id` o `item_id` recién creado), `status TEXT NOT NULL CHECK (status IN ('pending', 'sending', 'conflict', 'rejected'))`, `error_code TEXT`, `error_message TEXT`, `attempts INTEGER NOT NULL DEFAULT 0`, `created_at TEXT NOT NULL`, `updated_at TEXT NOT NULL`.

3. **`local_intents`**
   * Propósito: plegado optimista sobre las lecturas de UI para que el almacenista vea de inmediato sus cambios offline (`-1/+1`, transferencias, conteos, nuevos ítems, cuarentenas) sin alterar las tablas `*_view`.
   * Columnas: `operation_id TEXT PRIMARY KEY REFERENCES sync_outbox(operation_id) ON DELETE CASCADE`, `entity_type TEXT NOT NULL`, `entity_id TEXT NOT NULL`, `intent_kind TEXT NOT NULL`, `delta_json TEXT NOT NULL`, `active INTEGER NOT NULL DEFAULT 1` (`1` mientras `pending`/`sending`; pasa a `0` si entra en `conflict`/`rejected` manteniendo la operación visible en «Por revisar»), `occurred_at TEXT NOT NULL`.

4. **`media_cache_queue`**
   * Propósito: almacenar fotos/documentos capturados sin red y cachear descargas desde Garage.
   * Columnas: `media_id TEXT PRIMARY KEY` (UUIDv7), `purpose TEXT NOT NULL`, `local_path TEXT NOT NULL`, `mime_type TEXT NOT NULL`, `byte_size INTEGER NOT NULL`, `sha256 TEXT NOT NULL`, `upload_status TEXT NOT NULL CHECK (upload_status IN ('local_pending', 'uploading', 'confirmed', 'cached_only', 'failed'))`, `last_error TEXT`, `created_at TEXT NOT NULL`, `updated_at TEXT NOT NULL`.
