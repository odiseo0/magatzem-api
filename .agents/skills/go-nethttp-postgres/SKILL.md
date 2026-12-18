---
name: go-nethttp-postgres
description: Hexagonal architecture, Go 1.22+ stdlib net/http handlers, PostgreSQL (pgx/v5) transactions and row locking, Garage S3 presigning, RFID ingestion, and sync rules for magatzem-api. Use whenever creating or modifying Go packages, SQL migrations, HTTP endpoints, Garage media flows, or sync/RFID handlers.
---

# Magatzem API — Go `net/http` + PostgreSQL + Garage

Follow these rules across `magatzem-api`. Always pair framework/library API work with `docs-first-framework-code`.

## 1. Hexagonal Package Structure & Boundaries

```text
magatzem-api/
├── cmd/
│   ├── api/                    # HTTP server wiring & graceful shutdown
│   └── export-contracts/       # Authoritative contracts/api-v1/ exporter & checker
├── contracts/api-v1/
├── migrations/                 # Versioned PostgreSQL SQL migrations
└── internal/
    ├── platform/
    │   ├── config/             # Typed environment configuration
    │   ├── db/                 # pgxpool, WithTx / WithRepeatableReadTx, DBTX interface
    │   ├── httputil/           # Middlewares, strict JSON decode, error envelope, slog
    │   └── storage/            # Garage S3 client (aws-sdk-go-v2)
    └── {auth,workspaces,media,inventory,rfid,analytics,sync,audit}/
        ├── domain/             # Pure models, enums, FEFO/ABC/ROP/EOQ rules, domain errors
        ├── application/        # Use cases opening a single DB transaction
        ├── repository/         # pgx/v5 DAOs accepting DBTX (never Commit/Rollback)
        └── http/               # Go net/http handlers & DTO mapping
```

- **`domain/`** must have zero imports of `net/http`, `pgx`, or `aws-sdk-go-v2`.
- **Cross-component boundaries:** never import another component's `repository/` package; cross-component calls go through public `application/` use cases or narrow interfaces.
- **Keep client out:** never duplicate SQLite schemas or desktop/mobile UI assumptions inside `magatzem-api`.

## 2. Go 1.22+ `net/http` Conventions

- Route using Go 1.22+ `http.NewServeMux()` patterns (`"METHOD /v1/.../{id}"`) and extract path params with `r.PathValue("id")`.
- Wrap the router in composable middlewares: `RequestID` → `StructuredLogger(log/slog)` → `RecoverPanic` → `Auth` → `WorkspaceRBAC`. Never log raw bearer tokens, passwords, or `integration_tokens`.
- **Strict JSON decoding:** limit request body size (`http.MaxBytesReader`), decode with `dec.DisallowUnknownFields()`, and reject trailing non-whitespace bytes after the first JSON value.
- **Uniform error envelope:** map every domain error to `{ "error": { "code", "message", "details", "requestId" } }` per `docs/api-v1.md` §1.1.
- Set explicit `http.Server` timeouts (`ReadHeaderTimeout`, `ReadTimeout`, `WriteTimeout`, `IdleTimeout`) and graceful shutdown on `SIGINT`/`SIGTERM`.

## 3. PostgreSQL & `pgx/v5` Transactional Discipline

- **Single transaction per use case:** `application` opens one transaction (`db.WithTx` for mutations, `db.WithRepeatableReadTx` for sync snapshots). Repositories accept `DBTX` (`pgx.Tx` or pool/conn interface) and **never** call `Commit` or `Rollback`.
- **Deterministic row locking:** acquire `SELECT ... FOR UPDATE` on `stock_balances` and `batches` in consistent order (e.g., `(item_id, location_id)` and `expires_at ASC, id ASC`) to prevent deadlocks under concurrent moves.
- **Zero silent negative stock:** reject any outflow leaving `qty_on_hand < 0` or `qty_remaining < 0` with `INSUFFICIENT_STOCK` (`409 Conflict`).
- **Kardex immutability:** `inventory_movements` is strictly *append-only* (`SELECT, INSERT` only for `magatzem_runtime`, guarded by anti-`UPDATE`/`DELETE` trigger).
- **Exact money types:** never use `float64` for `NUMERIC(12, 2)` costs or sale prices; use exact decimal representation serialized as strings (`"12.50"`) paired with `currency`.
- **Multi-tenant composite FKs:** every query and foreign key must scope by `workspace_id`.

## 4. Garage S3 (`aws-sdk-go-v2`) Presigned Flow

- Configure `s3.Options` with `BaseEndpoint`, configured Garage `Region`, and `UsePathStyle: true` (configurable for vhost setups). Check SigV4 checksum header compatibility with Garage.
- **Never proxy file binaries through Go API handlers.** Issue short-TTL `PresignPutObject` (`POST /v1/media/presign-upload`) and `PresignGetObject` (`GET /v1/media/{mediaId}/presign-download`).
- **Never hold a PostgreSQL transaction open across S3 network I/O:** in `POST /v1/media/{mediaId}/confirm`, call `HeadObject` against Garage *before* opening the DB transaction to transition `media_assets` from `pending_upload` to `ready`.

## 5. RFID Ingestion & Sync Rules

- **RFID burst deduplication:** in `POST /v1/rfid/scan-sessions`, deduplicate incoming `reads` by `(session_id, epc)` preserving `first_seen_at`, `last_seen_at`, and `read_count`.
- **Non-blocking dock behavior:** resolve known active tags to movements inside the Kardex engine; log unregistered EPCs as `unknown_rfid_tag` incidents (`external_scan_events.resolution = 'unknown_tag'`) without aborting valid tags in the same batch.
- **Idempotency & sync log:** guard `POST /v1/sync/operations` and `POST /v1/rfid/scan-sessions` via `(workspace_id, operation_id)` (`sync_operation_receipts`), and emit `sync_change_log` rows atomically inside the mutating transaction.
