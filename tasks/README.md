# Plan and Task Names

Use one stable ID for each body of planned work.

## Plan ID

Format:

```text
P-YYYYMMDD-NN-short-slug
```

Example:

```text
P-20261218-01-api-postgres-foundation
```

- `P` means plan.
- `YYYYMMDD` is the local creation date.
- `NN` is the next two-digit plan number for that date, starting at `01`.
- `short-slug` is two to five lowercase words that name the outcome.

Scan `tasks/` before assigning `NN`. Do not reuse or rename a plan ID after creation.

## Plan files

Each plan has its own folder:

```text
tasks/
└── P-20261218-01-api-postgres-foundation/
    ├── plan.md
    └── todo.md
```

Keep completed and superseded plan folders. They are project history.

If the user selects an external tracker, keep `plan.md` in the plan folder and put tracker links in it. Do not create a duplicate `todo.md`.

## Task and checkpoint IDs

Use task IDs in order:

```text
T01
T02
T03
```

Use checkpoint IDs in order:

```text
C01
C02
```

Within a plan, short references such as `T02` are enough. Across plans, use the full reference:

```text
P-20261218-01-api-postgres-foundation/T02
```

Do not renumber tasks or checkpoints after the user approves the plan. Append new IDs instead.

## Status values

Plan status:

```text
Draft
Approved
In progress
Blocked
Completed
Superseded
```

Task status:

```text
Todo
In progress
Blocked
Done
```

Only the user can move a plan from `Draft` to `Approved`. Keep at most one task `In progress` unless the approved plan calls for parallel work.

When a plan is superseded, keep it and link to the plan that replaces it.

Do not reopen or rewrite a completed or superseded plan. Create a new plan ID and link the related older plan.

## Architecture checks for each plan

Read [architecture.md](../docs/architecture.md), [database-schema.md](../docs/database-schema.md), [api-v1.md](../docs/api-v1.md), and [investigacion-inicial.md](../docs/investigacion-inicial.md). Closed plans record past work; they do not override the current architecture.

Each new plan must state:

- The component owner (`auth`, `workspaces`, `media`, `inventory`, `rfid`, `analytics`, `sync`, `audit`), hexagonal packages (`domain`, `application`, `repository`, `http`), PostgreSQL migrations/constraints, and HTTP or sync contract changes.
- Transactionality and concurrency: single transaction boundary in `application`, deterministic `SELECT ... FOR UPDATE` lock ordering on `stock_balances` and `batches`, `REPEATABLE READ` for sync snapshots, idempotency via `operation_id` / `sync_operation_receipts`, and external Garage S3 calls (`PresignPutObject`, `HeadObject`, `PresignGetObject`) executed outside open database transactions.
- Multi-tenant and RBAC checks: composite `workspace_id` foreign keys, negative cross-workspace and missing-permission/scope tests, and online-only enforcement for member permission and integration-token changes.
- Focused checks for concurrency races, `INSUFFICIENT_STOCK` / `VERSION_CONFLICT` rejections, FEFO batch validation, RFID burst deduplication, and `contracts/api-v1/` export validation. State which client-side or live-hardware checks are outside the plan.
- Which SQL migrations, shared domain types, and `contracts/api-v1/` definitions must be fixed before independent tasks can run in parallel. Name the shared files and integration owner.

Keep one owner for each contract source across the two repositories (`magatzem-api` owns `contracts/api-v1/`, server authority, PostgreSQL migrations, and Garage presigning; `magatzem` owns local SQLite projections/outbox and native desktop/mobile UI). Keep client UI and SQLite implementation out of `magatzem-api` plans.

For a base that enables later work, give each task a reason, the components it enables, and its prerequisites. Do not create empty packages only to match a directory tree.
