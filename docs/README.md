# Documentación de `magatzem-api`

**Fecha:** 2026-12-18  
**Estado:** Implementación v1 completada (Fase 1 + Fase 2)  
**Ámbito:** Backend autoritativo y motor transaccional de `magatzem` (Go 1.22+ `net/http` stdlib + PostgreSQL + Garage S3), encargado de la autoridad de datos, migraciones SQL, Kardex/FEFO, analítica ABC/ROP/EOQ/KPIs, sincronización incremental, ingesta RFID externa y emisión de URLs prefirmadas.

---

## Arquitectura de Dos Repositorios (Sin Monorepo)

| Repositorio | Responsabilidad | Stack principal |
| :--- | :--- | :--- |
| **`magatzem-api`** *(este repositorio)* | **API REST autoritativa**, migraciones PostgreSQL, emisión de URLs prefirmadas Garage, ingesta RFID externa, analítica y generación oficial de `contracts/api-v1/`. | **Go (`net/http` stdlib) + PostgreSQL (`pgx/v5`) + Garage (S3)** |
| **`magatzem`** *(repositorio hermano)* | Aplicación cliente nativa de **Escritorio y Móvil** (*offline-first*) enfocada en los 4 momentos reales de almacén. Consume una copia fijada de `contracts/api-v1/`. | **Rust + GPUI + SQLite** |

---

## Índice de Documentos

| Documento | Propósito |
| :--- | :--- |
| [architecture.md](architecture.md) | **Arquitectura técnica:** estructura hexagonal en Go `net/http`, fronteras entre componentes, flujo de medios con Garage, ingesta RFID externa, sincronización *offline-first* y RBAC. |
| [database-schema.md](database-schema.md) | **Esquema físico de datos:** tablas, claves compuestas por `workspace_id`, `CHECK`s, índices y trigger de Kardex inmutable en PostgreSQL; derivación analítica (ABC, ROP/EOQ y 4 KPIs); y proyección SQLite del cliente. |
| [api-v1.md](api-v1.md) | **Contrato HTTP v1 y Sync:** endpoints REST `/v1`, códigos de error, flujo presigned con Garage, ingesta de sesiones RFID (`POST /v1/rfid/scan-sessions`), recepción a ciegas, analítica y operaciones *offline* vs. *online-only*. |
| [investigacion-inicial.md](investigacion-inicial.md) | **Fuente de verdad funcional:** diagnóstico PyME, 20 fuentes NotebookLM, comparativa de mercado, aprendizajes de Nightingale, adopción progresiva, soporte RFID y referencia conceptual de datos. |
| [investigacion-importacion-exportacion-pdf.md](investigacion-importacion-exportacion-pdf.md) | **Investigación técnica de Fase 3:** cargas masivas Excel/CSV blindadas (*staging + dry-run*), exportación segura OWASP, PDFs *self-hosted* con Gotenberg v8, comparativa vs. referentes y auditoría contra esquema/código actual. |
| [roadmap.md](roadmap.md) | **Roadmap y trabajo futuro:** línea base v1 cerrada, Fase 3 operativa (Docker, CI `-race`, `/readyz`, métricas, workers de retención, E2E reales) y evolución funcional `v1.1` / `v2`. |

---

## Propiedad y Gobernanza de Contratos (`contracts/api-v1/`)

1. **`magatzem-api` es el productor autoritativo** del paquete `contracts/api-v1/` (especificación OpenAPI, esquemas JSON de modelos públicos, catálogo de operaciones de sincronización y códigos de error), de las migraciones SQL de PostgreSQL y de las credenciales/prefirmado de Garage.
2. **`magatzem` consume una copia fijada (*vendored*)** de `contracts/api-v1/` y no tiene acceso directo a PostgreSQL ni a claves de Garage.
3. Ningún cambio en rutas, enums, payloads de sincronización o reglas de validación se implementa en código sin actualizar primero la documentación correspondiente y verificar el exportador `contracts/api-v1/`.

---

## Gobernanza y Guías de Trabajo

* **Guía principal del agente e invariantes:** [AGENTS.md](../AGENTS.md)
* **Planificación y nomenclatura de tareas (`P-YYYYMMDD-NN-slug`):** [tasks/README.md](../tasks/README.md)
* **Skills operativas del workspace:** [.agents/skills/](../.agents/skills/) (`go-nethttp-postgres`, `planning-task-breakdown`, `minimal-code`, `docs-first-framework-code`, `code-review`).
