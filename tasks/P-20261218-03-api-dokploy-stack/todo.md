# Task List: P-20261218-03-api-dokploy-stack

**Plan:** [plan.md](plan.md)
**Updated:** 2026-12-18

---

## T01: Crear `Dockerfile` multi-stage liviano (`api` + `migrate`), `.dockerignore` y limpiar `.gitignore`

**Status:** Todo

**Description:** Crear `./Dockerfile` multi-stage liviano usando `golang:1.26-alpine` en etapa *builder* (`CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w"` para `./cmd/api` y `./cmd/migrate`, cacheando `go.mod`/`go.sum`) y `gcr.io/distroless/static-debian12:nonroot` en etapa *runtime* copiando únicamente `/api` y `/migrate` (`USER nonroot:nonroot`, `EXPOSE 8080`). Crear `.dockerignore` excluyendo `.git/`, `tasks/`, `docs/`, `*.exe`, `.env` y binarios locales; añadir `*.exe` a `.gitignore`. Habilita `T03` sin arrastrar herramientas pesadas.

**Acceptance criteria:**
- [ ] `Dockerfile` compila `/api` y `/migrate` estáticamente en `golang:1.26-alpine` y corre en `gcr.io/distroless/static-debian12:nonroot` sin shell ni código fuente en la imagen final.
- [ ] `.dockerignore` excluye `.git`, `.env`, `tasks/`, `docs/` y `*.exe`; `.gitignore` ignora `*.exe`.
- [ ] `docker build -t magatzem-api:local .` completa limpiamente produciendo una imagen liviana.

**Verification:**
- [ ] Focused tests: `docker build -t magatzem-api:local .`
- [ ] Build or broader check: `go vet ./...; go build ./cmd/api ./cmd/migrate`
- [ ] Manual check: confirmar con `docker image ls magatzem-api:local` tamaño liviano y con `docker run --rm --entrypoint /api magatzem-api:local` que arranca validando config sin `.env` embebido.

**Dependencies:** None

**Files likely touched:**
- `Dockerfile`
- `.dockerignore`
- `.gitignore`

**Estimated scope:** S

---

## T02: Crear `docker/postgres/init-dbs.sh` (PG16 `OWNER authentik` + `magatzem_app`), `docker/garage/garage.toml` y regla `*.sh` LF en `.gitattributes`

**Status:** Todo

**Description:** Añadir `*.sh text eol=lf` en `.gitattributes` para evitar errores `CRLF` en Alpine al editar desde Windows. Crear `docker/postgres/init-dbs.sh` (montado en `/docker-entrypoint-initdb.d/` de `postgres:16-alpine`) que: (1) pasa contraseñas de forma segura con `psql -v var="$PASS"` (`:'var'`), (2) crea primero el rol `authentik` y luego `CREATE DATABASE authentik OWNER authentik;` (requerido en PG 16), y (3) crea la base `magatzem`, el rol `magatzem_runtime` (`NOLOGIN`) y el usuario operativo `magatzem_app` (`IN ROLE magatzem_runtime`, sin `SUPERUSER`/`CREATEDB`/`CREATEROLE`) usando `MAGATZEM_APP_DB_PASSWORD`. Crear `docker/garage/garage.toml` v2 nodo único (`db_engine = "sqlite"`, `replication_factor = 1`, `s3_region = "garage"`) **omitiendo** `rpc_secret`, `admin_token` y `*_file` para que Garage tome `GARAGE_RPC_SECRET` y `GARAGE_ADMIN_TOKEN` del entorno nativo. Habilita `T03`.

**Acceptance criteria:**
- [ ] `.gitattributes` fuerza `eol=lf` para `*.sh`; `init-dbs.sh` asigna `OWNER authentik` en PostgreSQL 16, separa `magatzem_app` (`magatzem_runtime`) del dueño y no interpola contraseñas en SQL crudo.
- [ ] `docker/garage/garage.toml` configura Garage v2 nodo único (`:3900`, `:3901`, `:3903`, `s3_region = "garage"`) sin secretos ni sintaxis `*_file = "env:..."` inválida.

**Verification:**
- [ ] Focused tests: verificar que `init-dbs.sh` tiene `LF` puro (`\r` ausente), sintaxis POSIX (`sh -n`) y que `garage.toml` no contiene `rpc_secret` / `admin_token` / `env:`.
- [ ] Build or broader check: `go vet ./...` *(sin cambios de código Go)*.
- [ ] Manual check: confirmar ausencia de contraseñas o tokens reales en todos los archivos.

**Dependencies:** None

**Files likely touched:**
- `docker/postgres/init-dbs.sh`
- `docker/garage/garage.toml`
- `.gitattributes`

**Estimated scope:** S

---

## T03: Crear `docker-compose.yml` para Dokploy (`postgres` TCP check, sin Redis ni `docker.sock`, `gotenberg` interno) y `.env.dokploy.example`

**Status:** Todo

**Description:** Crear `docker-compose.yml` con tags fijados (sin `:latest`): `postgres` (`postgres:16-alpine`, healthcheck TCP `pg_isready -h 127.0.0.1 -U $$POSTGRES_USER -d $$POSTGRES_DB`), `migrate` (`build: .`, `entrypoint: ["/migrate"]`, `restart: "no"`), `api` (`build: .`, `entrypoint: ["/api"]`, conectado como `magatzem_app`, `GOTENBERG_URL=http://gotenberg:3000`, `depends_on` `migrate: service_completed_successfully`), `garage` (`dxflrs/garage` v2 fijado con `GARAGE_RPC_SECRET` y `GARAGE_ADMIN_TOKEN` por env), `authentik-server` + `authentik-worker` (`ghcr.io/goauthentik/server` fijado `>= 2025.10`, **sin Redis**, `authentik-worker` sin `/var/run/docker.sock` ni `root`), y `gotenberg` (`build: ./docker/gotenberg`, solo en red `internal`). Exponer únicamente `api:8080`, `authentik-server:9000` y `garage:3900` vía `dokploy-network` (`external: true`) sin `ports:` fijos en host ni `container_name:`. Crear `.env.dokploy.example` con `GARAGE_REGION=garage`, `GARAGE_USE_PATH_STYLE=true` y las 4 `GARAGE_ENDPOINT`/`BUCKET`/`ACCESS_KEY_ID`/`SECRET_ACCESS_KEY` **vacías** para arranque Día 0 sin crash-loop. Habilita `T04`.

**Acceptance criteria:**
- [ ] `docker compose --env-file .env.dokploy.example config` valida sin errores, sin `:latest`, sin `redis`, sin `docker.sock`, sin `ports:` en host y con `pg_isready -h 127.0.0.1`.
- [ ] `.env.dokploy.example` deja vacías las 4 `GARAGE_*` de conexión/llaves para arranque Día 0 sano (`/healthz -> 200`), pasa `GARAGE_RPC_SECRET` + `GARAGE_ADMIN_TOKEN` a Garage y fija `GARAGE_REGION=garage` y `GOTENBERG_URL=http://gotenberg:3000`.
- [ ] `dokploy-network` conecta únicamente `api`, `authentik-server` y `garage` S3; `postgres` y `gotenberg` permanecen solo en `internal`.

**Verification:**
- [ ] Focused tests: `docker compose --env-file .env.dokploy.example config > $null`
- [ ] Build or broader check: `docker compose --env-file .env.dokploy.example build api gotenberg`
- [ ] Manual check: confirmar que `migrate` usa el usuario dueño de `magatzem` y `api` usa `magatzem_app`.

**Dependencies:** T01, T02

**Files likely touched:**
- `docker-compose.yml`
- `.env.dokploy.example`

**Estimated scope:** M

---

## T04: Escribir guía operativa `docs/deploy-dokploy.md` (incluyendo Día 0 Garage, Cloudflare DNS-only y primer workspace `owner`) y enlazarla en `docs/README.md`

**Status:** Todo

**Description:** Crear `docs/deploy-dokploy.md` concisa y accionable para Dokploy en servidor único: (1) crear proyecto Docker Compose y pegar `.env.dokploy.example` con las 4 `GARAGE_*` inicialmente vacías para Día 0; (2) mapear los 3 dominios HTTPS (`api.* -> api:8080`, `auth.* -> authentik-server:9000`, `s3.* -> garage:3900` en **DNS Only / nube gris** si usa Cloudflare); (3) primer deploy (`api` queda sano en `/healthz` mientras `garage` espera bootstrap); (4) ejecutar los 5 comandos de Garage v2 (`status`, `layout assign`, `layout apply`, `bucket create`, `key create` + `bucket allow`), rellenar las 4 `GARAGE_*` (`GARAGE_ENDPOINT=https://s3.<tu-dominio>`) y re-desplegar; (5) crear Provider OAuth2/OIDC PKCE (public client) en Authentik con `AUTHENTIK_ISSUER_URL` conservando `/` final; (6) iniciar sesión una vez para aprovisionar el usuario JIT y ejecutar el snippet SQL de 5 líneas en `postgres` para crear el primer `workspace` y asignarlo como `owner`; y (7) verificar `GET /healthz`, `GET /v1/auth/config` y `GET /v1/auth/me`. Enlazar en `docs/README.md`. Completa `C01`.

**Acceptance criteria:**
- [ ] `docs/deploy-dokploy.md` cubre en orden exacto: Día 0 sin crash-loop, nota Cloudflare DNS-only en `s3.*`, bootstrap Garage v2, Authentik PKCE, snippet SQL de primer `workspace` + `owner` y verificación final.
- [ ] `docs/README.md` enlaza a `deploy-dokploy.md` y todas las variables documentadas coinciden exactamente con `internal/platform/config/config.go` y `.env.dokploy.example`.

**Verification:**
- [ ] Focused tests: comprobar nombres de variables de entorno contra `internal/platform/config/config.go` y enlaces en `docs/README.md`.
- [ ] Build or broader check: `go vet ./...` *(sin cambios de código Go)*.
- [ ] Manual check: confirmar que la guía no asume Redis, proxy extra, `env:` en `garage.toml` ni endpoints inexistentes (`POST /v1/workspaces`).

**Dependencies:** T03

**Files likely touched:**
- `docs/deploy-dokploy.md`
- `docs/README.md`

**Estimated scope:** S

---

## C01: Después de T01–T04 (Stack Dokploy completo, liviano y verificado)
- [ ] `docker build` genera imagen `distroless` liviana con `/api` y `/migrate` funcionando sin shell ni artefactos extra
- [ ] `docker compose config` valida sin errores, sin Redis, sin `env:` inválido en `garage.toml`, sin secretos hardcodeados y con `gotenberg`/`postgres` aislados en red interna
- [ ] Revisión y aprobación del usuario
