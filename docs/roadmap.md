# Roadmap y Trabajo Futuro de `magatzem-api`

**Fecha:** 2026-12-18  
**Estado actual:** Backend v1 completado ([P-20261217-01-api-foundation](../tasks/P-20261217-01-api-foundation/plan.md) + [P-20261218-01-api-phase2-operations](../tasks/P-20261218-01-api-phase2-operations/plan.md) cerrados)  
**Propósito:** Registrar explícitamente las capacidades operativas, de observabilidad, evolución funcional (v1.1 / v2) y coordinación con el ecosistema cliente que quedaron fuera del alcance v1 para futuras fases planificadas bajo [tasks/README.md](../tasks/README.md).

---

## 1. Línea Base Cerrada en v1 (Fase 1 + Fase 2)

El backend `magatzem-api` cubre el 100 % del contrato funcional y técnico v1 documentado en [api-v1.md](api-v1.md), [database-schema.md](database-schema.md) y [architecture.md](architecture.md):

- **Autenticación y RBAC multi-tenant:** Verificación OIDC/JWKS para Authentik + `clientId` en `GET /v1/auth/config`, aprovisionamiento JIT, `WorkspaceRBAC` con permisos granulares (`inventory_read`, `inventory_use`, `inventory_manage`, `analytics_read`) y `integration_tokens` por *scopes* (`rfid:ingest`, `inventory:*`).
- **Catálogo, Kardex/FEFO y Operaciones de Piso:** Migraciones `0001`–`0007`, Kardex *append-only* inmutable, asignación FEFO determinista, `media` con URLs prefirmadas Garage S3 (`HeadObject` fuera de transacción DB), alertas (`/v1/alerts/summary`), plantillas iniciales idempotentes, incidencias rápidas con foto, conteos cíclicos y reposición + recepción a ciegas.
- **RFID UHF/NFC y Analítica:** CRUD/lookup de `rfid_tags`, ingesta deduplicada por ráfagas (`POST /v1/rfid/scan-sessions`) con incidencias `unknown_rfid_tag`, los 4 KPIs semanales (DOH, `% Stockout A`, Stock Muerto `> 90d`, GMROI + `costCoveragePct`), clasificación ABC (`80/15/5`) y recomendaciones ROP/EOQ con precisión exacta (`*big.Int`/`math/big.Rat`) aislada por `default_currency`.
- **Sync Offline-First y Contratos:** `GET /v1/sync/snapshot` (`REPEATABLE READ`, 13 entidades), `GET /v1/sync/changes` (`requiresSnapshot`), `POST /v1/sync/operations` (19 acciones offline + bloqueo explícito de acciones *online-only*), `GET /v1/sync/stream` (SSE), `POST /v1/sync/conflicts/{operationId}/resolve` y generación verificada de `contracts/api-v1/`.

---

## 2. Fase 3 (Sugerida): Producción, Operación y Hardening de Despliegue (`magatzem-api`)

Orientada a llevar el backend ya funcional a operación productiva reproducible, observable y automatizada:

### 2.1 Empaquetado, Infraestructura y CI/CD
- **`Dockerfile` multi-stage** optimizado (binario estático mínimo + migraciones embebidas/CLI `cmd/migrate`) y **`docker-compose`** de pila completa (`magatzem-api` + PostgreSQL + Garage S3 + Authentik).
- **Pipeline CI/CD en Linux:** ejecución obligatoria de `CGO_ENABLED=1 go test -race ./...` (complementando la verificación local sin CGO), `go vet ./...`, `go build ./...` y `go run ./cmd/export-contracts --check` en cada PR.

### 2.2 Observabilidad, Salud y Seguridad de Borde
- **Readiness dedicado (`GET /readyz`):** comprobación activa de PostgreSQL y conectividad con Garage (manteniendo `/healthz` liviano como *liveness*).
- **Telemetría (Prometheus / OpenTelemetry):** métricas de latencia e histogramas por endpoint `/v1/*`, conexiones SSE activas, tasa de colisiones `INSUFFICIENT_STOCK` / `VERSION_CONFLICT` en `/v1/sync/operations` y tiempos de transacciones PostgreSQL / llamadas S3.
- **Protección de borde HTTP:** *rate limiting* configurable por IP, `integration_token` y `workspace_id`, configuración explícita de CORS y manejo seguro de *trusted proxies*.

### 2.3 Workers de Mantenimiento y Retención
- **Limpieza de `media_assets` huérfanos:** tarea periódica para expirar registros en `pending_upload` antiguos y eliminar objetos no confirmados en Garage S3.
- **Compactación / retención de `sync_change_log` y `sync_operation_receipts`:** archivo o purga controlada por ventana de retención (apoyándose en `requiresSnapshot: true` ya implementado cuando el `cursor` de un cliente quede por debajo de `MIN(seq)`).

### 2.4 Pruebas E2E con Dependencias Reales
- **Suite E2E opcional (`integration_real`):** pruebas contra contenedores reales de **Authentik** (flujo PKCE + rotación de claves JWKS) y **Garage S3** (subida `PUT` real, `HeadObject` y descarga `GET`), además de pruebas de carga y estrés concurrente sobre `POST /v1/movements` y `POST /v1/rfid/scan-sessions`.

---

## 3. Evolución Funcional Futura (`v1.1` / `v2`)

Capacidades funcionales de producto a evaluar mediante nuevos planes `tasks/P-YYYYMMDD-NN-slug/` según demanda operativa:

- **Ciclo de vida de workspaces e invitaciones por REST:** creación/administración de workspaces (`POST /v1/workspaces`) e invitaciones/onboarding de miembros desde la API sin depender únicamente de aprovisionamiento inicial o BD.
- **Exportación documental y etiquetado (investigado y pre-planificado):** generación de reportes (`.xlsx` en streaming, `.csv` UTF-8 BOM sanitizado, PDF de Kardex, conteos cíclicos, órdenes de reposición, reporte ejecutivo y catálogo visual con Gotenberg v8) y planchas de etiquetas QR/Barcode vectoriales; además de **cargas masivas blindadas** (`.xlsx`/`.csv` con *staging + dry-run* y reporte corregible). Ver investigación detallada en [investigacion-importacion-exportacion-pdf.md](investigacion-importacion-exportacion-pdf.md) y borrador de plan en [P-20261218-02-api-imports-exports-pdf](../tasks/P-20261218-02-api-imports-exports-pdf/plan.md) (`Draft`).
- **Impresión industrial térmica avanzada (ZPL directo / codificación EPC):** soporte de comandos nativos térmicos sobre hardware local para fase posterior de piso/RFID.
- **Notificaciones y alertas programadas:** envío automático de resumen ejecutivo semanal (lunes) y alertas proactivas de vencimientos (`30d`/`60d`/`90d`) o stock bajo vía webhook, correo o WhatsApp.
- **Analítica multi-moneda con tasas de cambio:** soporte opcional de conversión histórica/vigente para almacenes que operan simultáneamente en múltiples monedas (manteniendo por defecto el aislamiento estricto actual a `default_currency` para evitar sumas heterogéneas).
- **Ajuste de rutas OpenAPI 3.1 para `v2` (compatibilidad estricta):** en `v1` se conservaron `/v1/rfid/tags/{epc}` (`GET`) y `/v1/rfid/tags/{tagId}` (`PATCH`) por compatibilidad con `http.ServeMux` y [api-v1.md](api-v1.md). En un futuro `v2` podrían separarse jerárquicamente (p. ej. `/v1/rfid/tags/by-epc/{epc}`) para evitar plantillas de ruta equivalentes en OpenAPI 3.1.

---

## 4. Coordinación con el Ecosistema Cliente (`magatzem`)

*(Trabajo perteneciente al repositorio hermano `magatzem`, documentado aquí únicamente como referencia de integración)*

1. **Vendoring de contratos definitivos:** sincronizar la copia fijada de `contracts/api-v1/` desde `magatzem-api` hacia `magatzem`.
2. **Integración E2E cliente ↔ servidor:** completar los flujos operativos de escritorio (`P-20261218-03-desktop-ops-workflows`) y validar de extremo a extremo el cliente Rust/GPUI/SQLite contra una instancia real de `magatzem-api`.
3. **Móvil y hardware físico:** desarrollo de la fase móvil (`magatzem-mobile`) y adaptadores reales de `HardwareBridge` (cámara QR/código de barras, escáneres HID/Bluetooth, lectores RFID UHF/NFC e impresoras térmicas).
