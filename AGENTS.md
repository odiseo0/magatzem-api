# Magatzem API — Agent Guide

`magatzem-api` is the authoritative REST, transactional Kardex/FEFO, RFID ingestion, analytics, Garage presigning, and offline-sync backend (**Go 1.22+ `net/http` + PostgreSQL + Garage S3**) serving the separate client repository **`magatzem`** (**Rust + GPUI + SQLite**). No monorepo.

## Code Navigation
- If a `.codegraph/` directory exists at the repo root, use `codegraph_explore` (MCP) or `codegraph explore "<query>"` before grep/reading files to trace symbols and call paths. Otherwise skip CodeGraph.

## Where to Read First
| Task | Read |
|---|---|
| System architecture, Go hexagonal components, Garage & sync | [docs/architecture.md](docs/architecture.md) |
| PostgreSQL physical schema, triggers & analytical derivations | [docs/database-schema.md](docs/database-schema.md) |
| HTTP REST `/v1`, error codes, Sync & RFID ingestion contracts | [docs/api-v1.md](docs/api-v1.md) |
| Functional warehouse research, methodologies & domain scope | [docs/investigacion-inicial.md](docs/investigacion-inicial.md) |
| Docs index & contract governance | [docs/README.md](docs/README.md) |
| Active plans & task rules | [tasks/README.md](tasks/README.md) |

## Skills (`.agents/skills/`)
- **Go `net/http`, `pgx/v5`, PostgreSQL & Garage S3 patterns:** [go-nethttp-postgres](.agents/skills/go-nethttp-postgres/SKILL.md)
- **Multi-component / migration planning:** [planning-task-breakdown](.agents/skills/planning-task-breakdown/SKILL.md)
- **Implementation & bug fixes:** [minimal-code](.agents/skills/minimal-code/SKILL.md)
- **Framework/library API work (Go stdlib `net/http`, `pgx/v5`, `aws-sdk-go-v2`, PostgreSQL DDL):** [docs-first-framework-code](.agents/skills/docs-first-framework-code/SKILL.md)
- **Pre-merge / diff review:** [code-review](.agents/skills/code-review/SKILL.md)

## Workflow & Domain Invariants
- Read the relevant `docs/` specification before changing domain behavior; keep `docs/` and `contracts/api-v1/` aligned with code.
- Plan broad work in `tasks/P-YYYYMMDD-NN-slug/`; stop at checkpoints for user approval; never commit, push, or deploy without explicit user request.
- **Two-repo isolation (no monorepo):** `magatzem-api` owns server authority, PostgreSQL migrations, Garage S3 credentials/presigning, and `contracts/api-v1/`. Keep desktop/mobile Rust/GPUI/SQLite code out of `magatzem-api`.
- **Hexagonal & transactional discipline:** organize components under `internal/<component>/{domain,application,repository,http}`; `domain` never imports `net/http` or `pgx`; all shared-state mutations run in a single transaction managed by `application` (DAOs accept `Tx` and never commit); external I/O (Garage S3 calls, webhooks) must never run inside open DB transactions.
- **Multi-tenant & RBAC isolation:** enforce `workspace_id` with composite FKs `(workspace_id, id)` on every multi-tenant table; re-authorize every request against current `workspace_members` permissions (`inventory_read`, `inventory_use`, `inventory_manage`, `analytics_read`) or `integration_tokens` scopes (`rfid:ingest`, `inventory:read`, `inventory:use`, `inventory:manage`).
- **Warehouse transactional invariants:** Kardex (`inventory_movements`) is immutable *append-only* (`magatzem_runtime` role `SELECT, INSERT` only + anti-`UPDATE`/`DELETE` trigger); acquire `SELECT ... FOR UPDATE` on `stock_balances` and `batches` in deterministic order; never allow silent negative stock (`409 CONFLICT / INSUFFICIENT_STOCK`); enforce automatic FEFO (`expires_at ASC, id ASC` over active non-expired batches) on fast outflows; block positive cycle-count deltas without batch/expiry on `expirable_consumable`; keep `rfid_tags` N:1 physical instance identity separate from SKU/barcode and deduplicate `external_scan_sessions` bursts without aborting on `unknown_rfid_tag`.
- **Contract & sync discipline:** every accepted state change writes `sync_change_log` and (for sync operations) `sync_operation_receipts` atomically in the same transaction; sync snapshots run in `REPEATABLE READ`.

## Verification
*(Active once the Go module is initialized)*
- Static checks & unit tests: `go vet ./...` and `go test ./...`
- Race detector: `go test -race ./...`
- Contracts export verification (once `cmd/export-contracts` exists): `go run ./cmd/export-contracts --check`
