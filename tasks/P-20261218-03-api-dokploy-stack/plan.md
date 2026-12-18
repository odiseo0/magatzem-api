# P-20261218-03-api-dokploy-stack: Despliegue Sencillo Self-Hosted en Dokploy (`api`, `postgres`, `garage`, `authentik`, `gotenberg`)

**Status:** Draft
**Created:** 2026-12-18
**Updated:** 2026-12-18
**Task list:** [todo.md](todo.md)
**Planes previos relacionados:** [P-20261217-01-api-foundation](../P-20261217-01-api-foundation/plan.md) (`Completed`), [P-20261218-01-api-phase2-operations](../P-20261218-01-api-phase2-operations/plan.md) (`Completed`), [P-20261218-02-api-imports-exports-pdf](../P-20261218-02-api-imports-exports-pdf/plan.md) (`In progress` — ya aportó `docker/gotenberg/Dockerfile` y `GOTENBERG_*`)

## Overview

Definir e implementar la infraestructura mínima y liviana necesaria para correr **Magatzem** en un **único servidor self-hosted con Dokploy** mediante Docker Compose, sin complejidad accidental ni piezas innecesarias:

1. **Imagen multi-stage ultra liviana (`T01`):** un único `./Dockerfile` basado en `golang:1.26-alpine` (`CGO_ENABLED=0`) hacia `gcr.io/distroless/static-debian12:nonroot` que compila e incluye únicamente los binarios `/api` y `/migrate` (con migraciones SQL embebidas vía `migrations.FS`), más `.dockerignore` y limpieza de `.gitignore` (`*.exe`).
2. **Inicialización mínima de PostgreSQL 16 y Garage v2 (`T02`):**
   - `docker/postgres/init-dbs.sh` (con `*.sh text eol=lf` garantizado en `.gitattributes` para evitar `CRLF` desde Windows): crea de forma idempotente el rol `authentik` + `CREATE DATABASE authentik OWNER authentik;` (obligatorio en PostgreSQL 16), la base `magatzem` y el usuario restringido `magatzem_app` (`IN ROLE magatzem_runtime`) pasando contraseñas de forma segura mediante variables `psql -v` (`:'var'`).
   - `docker/garage/garage.toml`: configuración de Garage v2 nodo único (`db_engine = "sqlite"`, `replication_factor = 1`, `s3_region = "garage"`), **omitiendo** `rpc_secret`, `admin_token` y `*_file` porque Garage lee directamente las variables de entorno nativas `GARAGE_RPC_SECRET` y `GARAGE_ADMIN_TOKEN`.
3. **Stack Docker Compose listo para Dokploy (`T03`):** `docker-compose.yml` + `.env.dokploy.example` con los servicios estrictamente necesarios:
   - `postgres` (`postgres:16-alpine`, red interna, healthcheck TCP `pg_isready -h 127.0.0.1 -U $$POSTGRES_USER -d $$POSTGRES_DB`).
   - `migrate` (imagen `./Dockerfile` con `entrypoint: ["/migrate"]`, `restart: "no"`, ejecuta migraciones antes de arrancar `api`).
   - `api` (imagen `./Dockerfile` con `entrypoint: ["/api"]`, puerto interno `8080`, redes `internal` + `dokploy-network`, `depends_on` `migrate: service_completed_successfully`, conectado como `magatzem_app` y usando `GOTENBERG_URL=http://gotenberg:3000`).
   - `garage` (`dxflrs/garage:v2.x` fijado, leyendo `GARAGE_RPC_SECRET` y `GARAGE_ADMIN_TOKEN` por entorno, S3 en `:3900` sobre `internal` + `dokploy-network`, Admin API `:3903` solo en `internal`).
   - `authentik-server` + `authentik-worker` (`ghcr.io/goauthentik/server` versión fijada `>= 2025.10`, **sin Redis** porque Authentik eliminó Redis oficialmente; `authentik-worker` sin montar `docker.sock` ni correr como `root`; solo `authentik-server:9000` en `dokploy-network`).
   - `gotenberg` (reutiliza `./docker/gotenberg/Dockerfile` ya existente en el repo, `:3000` **solo en `internal`**, sin exposición pública ni Basic Auth necesaria).
   - En `.env.dokploy.example`, las 4 variables `GARAGE_ENDPOINT`, `GARAGE_BUCKET`, `GARAGE_ACCESS_KEY_ID` y `GARAGE_SECRET_ACCESS_KEY` quedan inicialmente vacías para permitir el arranque Día 0 de `api` (`200 /healthz`) antes de crear bucket/llave en Garage (`GARAGE_REGION=garage` fijo).
4. **Guía operativa concisa de despliegue (`T04`):** `docs/deploy-dokploy.md` con los 3 dominios HTTPS en Dokploy (`api.*`, `auth.*`, `s3.*` + nota DNS-Only si se usa Cloudflare), secuencia Día 0 (levantar stack → bootstrap Garage v2 en 5 comandos → rellenar las 4 env vars `GARAGE_*` → redeploy), setup OIDC PKCE en Authentik, snippet SQL de 5 líneas para crear el primer `workspace` y asignar al usuario JIT como `owner`, y smoke check (`/healthz`, `/v1/auth/config`).

### Alcance explícitamente fuera de este plan (diferido por decisión del usuario)

- GitHub Actions, pipelines CI/CD o automatizaciones de release/deploy.
- Stack de métricas, trazas o recolección externa de logs (Prometheus, Grafana, OpenTelemetry).
- *Rate limiting* (interesante para un plan futuro posterior, fuera de este alcance inicial).
- Workers periódicos de limpieza de `media_assets` huérfanos o compactación de `sync_change_log`.
- Reverse proxy manual (`nginx`/`caddy` propio), ya que Dokploy provee Traefik + Let's Encrypt.
- Servicio **Redis** (eliminado oficialmente en Authentik `>= 2025.10`).
- Cualquier modificación de código Go de negocio o al repositorio cliente `d:\Github\magatzem`.

## Source of Truth

- Guía del repositorio e invariantes: [AGENTS.md](../../AGENTS.md)
- Configuración runtime y variables reales: [internal/platform/config/config.go](../../internal/platform/config/config.go), [.env.example](../../.env.example)
- Verificador OIDC sin red al arranque (`NewVerifier` solo valida sintaxis URL): [internal/auth/oidc/verifier.go](../../internal/auth/oidc/verifier.go)
- Binarios de servidor y migración: [cmd/api/main.go](../../cmd/api/main.go), [cmd/migrate/main.go](../../cmd/migrate/main.go)
- Migraciones PostgreSQL (`magatzem_runtime`): [migrations/0003_kardex_sync_audit_grants.sql](../../migrations/0003_kardex_sync_audit_grants.sql), [migrations/0004_integrity_hardening.sql](../../migrations/0004_integrity_hardening.sql), [migrations/0008_imports_exports_media_purposes.sql](../../migrations/0008_imports_exports_media_purposes.sql)
- Dockerfile Gotenberg ya presente en el repo: [docker/gotenberg/Dockerfile](../../docker/gotenberg/Dockerfile)
- Documentación base del servidor: [docs/architecture.md](../../docs/architecture.md), [docs/README.md](../../docs/README.md)

### Referencias verificadas (`docs-first-framework-code`)

- **Garage (`https://garagehq.deuxfleurs.fr`):** variables nativas `GARAGE_RPC_SECRET` y `GARAGE_ADMIN_TOKEN` soportadas desde v0.8.2 (`rpc_secret_file`/`admin_token_file` esperan ruta en disco y **no** soportan prefijo `env:`); `db_engine = "sqlite"` y `replication_factor = 1` en nodo único.
- **Authentik Compose (`>= 2025.10`, sin Redis):** servicios `postgresql`, `server` (`:9000`) y `worker` solamente.
- **PostgreSQL 16:** el esquema `public` requiere que el dueño de la base `authentik` sea el propio usuario `authentik` (`OWNER authentik`).
- **Go multi-stage + distroless:** `CGO_ENABLED=0` con `-trimpath -ldflags="-s -w"` sobre `gcr.io/distroless/static-debian12:nonroot` (certificados CA + `tzdata` + usuario no root; migraciones SQL embebidas en `/migrate` vía `//go:embed *.sql`).

## Architecture Decisions

1. **Imagen mínima única (`api` + `migrate`) sin shell ni toolchain en runtime:**
   - Una sola build multi-stage genera `/api` y `/migrate` dentro de `gcr.io/distroless/static-debian12:nonroot` (~15–20 MB totales).
   - `migrate` usa `entrypoint: ["/migrate"]` con `DATABASE_URL` del usuario dueño (`magatzem` / migrator) y corre una sola vez (`restart: "no"`), aplicando `0001`–`0008`.
   - `api` usa `entrypoint: ["/api"]`, depende de `migrate` (`condition: service_completed_successfully`) y se conecta como usuario restringido **`magatzem_app`** (`IN ROLE magatzem_runtime`), preservando el Kardex *append-only* en PostgreSQL.
2. **Enrutamiento nativo de Dokploy sin `ports:` fijos en host ni `container_name:`:**
   - No se exponen puertos en el host (`ports:`) ni `container_name:` estáticos; `api` (`:8080`), `authentik-server` (`:9000`) y `garage` S3 (`:3900`) se conectan a **`dokploy-network`** (`external: true`), mientras `postgres`, `migrate`, `authentik-worker`, `garage` admin (`:3903`) y `gotenberg` (`:3000`) permanecen aislados en `internal`.
   - Healthcheck TCP en `postgres`: `pg_isready -h 127.0.0.1 -U $$POSTGRES_USER -d $$POSTGRES_DB` para evitar que `migrate` o `authentik` conecten durante `initdb`.
   - En Dokploy se mapean **3 dominios HTTPS (Traefik):** `https://api.<tu-dominio>` (`8080`), `https://auth.<tu-dominio>` (`9000`), `https://s3.<tu-dominio>` (`3900`, en **DNS Only / nube gris** si usa Cloudflare).
3. **Bootstrap Día 0 seguro (`GARAGE_*` y `AUTHENTIK_*`):**
   - `config.go` (`loadGarageFromEnv`) aborta el arranque si alguna de las 4 variables (`GARAGE_ENDPOINT`, `GARAGE_BUCKET`, `GARAGE_ACCESS_KEY_ID`, `GARAGE_SECRET_ACCESS_KEY`) tiene valor mientras otra falta, pero arranca sano si las 4 están vacías (`/v1/media/*` devuelve `503` controlado). Por eso `.env.dokploy.example` deja esas 4 vacías para el primer arranque Día 0; tras crear el bucket y la llave en Garage, se completan las 4 juntas (`GARAGE_ENDPOINT=https://s3.<tu-dominio>`, URL pública HTTPS obligatoria para firmas SigV4 desde clientes externos) con `GARAGE_REGION=garage` y `GARAGE_USE_PATH_STYLE=true`.
   - `AUTHENTIK_ISSUER_URL` conserva la barra final (`https://auth.<tu-dominio>/application/o/magatzem/`); `authoidc.NewVerifier` solo valida sintaxis URL al iniciar (no hace HTTP durante boot), así que `api` arranca sin esperar a que el provider en Authentik exista.
4. **Gotenberg y `authentik-worker` internos con mínimo privilegio:**
   - `gotenberg` construye directamente `./docker/gotenberg` (ya existente en el repo) y escucha en `http://gotenberg:3000` únicamente dentro de `internal` (`GOTENBERG_URL=http://gotenberg:3000`).
   - `authentik-worker` no monta `/var/run/docker.sock` ni corre como `root`, compartiendo únicamente los volúmenes `authentik_media` y `authentik_templates` con `authentik-server`.
5. **Versiones fijadas, fin de línea LF y cero secretos en el repositorio:**
   - Imágenes/tags fijados (cero `:latest`), `*.sh text eol=lf` en `.gitattributes` y cero contraseñas/tokens reales en el repo (secretos de Garage pasados por variables `GARAGE_RPC_SECRET` y `GARAGE_ADMIN_TOKEN`, nunca en `garage.toml`).

## Dependency Order

```text
  T01 (Dockerfile multi-stage distroless + .dockerignore + .gitignore *.exe)
  T02 (docker/postgres/init-dbs.sh PG16 + docker/garage/garage.toml sin secretos + .gitattributes LF)  [en paralelo con T01]
  T01, T02 -> T03 (docker-compose.yml Dokploy + .env.dokploy.example Día 0)
           -> T04 (docs/deploy-dokploy.md + SQL primer workspace/owner + enlace en docs/README.md) -> [C01]
```

## Task List

- [ ] T01: Crear `Dockerfile` multi-stage liviano (`api` + `migrate`), `.dockerignore` y limpiar `.gitignore`
- [ ] T02: Crear `docker/postgres/init-dbs.sh` (PG16 `OWNER authentik` + `magatzem_app`), `docker/garage/garage.toml` y regla `*.sh` LF en `.gitattributes`
- [ ] T03: Crear `docker-compose.yml` para Dokploy (`postgres` TCP check, sin Redis ni `docker.sock`, `gotenberg` interno) y `.env.dokploy.example`
- [ ] T04: Escribir guía operativa `docs/deploy-dokploy.md` (incluyendo Día 0 Garage, Cloudflare DNS-only y primer workspace `owner`) y enlazarla en `docs/README.md`

### C01: Después de T01–T04 (Stack Dokploy completo, liviano y verificado)
- [ ] `docker build` genera imagen `distroless` liviana con `/api` y `/migrate` funcionando sin shell ni artefactos extra
- [ ] `docker compose config` valida sin errores, sin Redis, sin `env:` inválido en `garage.toml`, sin secretos hardcodeados y con `gotenberg`/`postgres` aislados en red interna
- [ ] Revisión y aprobación del usuario

## Risks and Mitigations

| Risk | Impact | Mitigation |
|---|---|---|
| Garage rechaza `garage.toml` si intenta usar `*_file = "env:..."` | High | Omitir `rpc_secret`, `admin_token` y `*_file` en `garage.toml`; pasar `GARAGE_RPC_SECRET` y `GARAGE_ADMIN_TOKEN` nativos vía `docker-compose.yml` (`T02`/`T03`). |
| Crash-loop de `api` en Día 0 por `GARAGE_ENDPOINT` seteado con bucket/llaves vacíos | High | Dejar las 4 `GARAGE_*` de conexión/bucket/llave vacías en `.env.dokploy.example` para Día 0 y completarlas juntas tras el bootstrap de Garage (`T03`/`T04`). |
| Fallo en `postgres` al arrancar desde Windows por `CRLF` en `init-dbs.sh` o permisos `public` en PG 16 | High | Añadir `*.sh text eol=lf` en `.gitattributes`, crear rol `authentik` antes de `CREATE DATABASE authentik OWNER authentik`, usar `psql -v` para contraseñas y healthcheck TCP `-h 127.0.0.1` (`T02`/`T03`). |
| Firmas SigV4 inválidas en Garage S3 por endpoint interno o proxy Cloudflare | High | Documentar `GARAGE_ENDPOINT=https://s3.<tu-dominio>` (`GARAGE_USE_PATH_STYLE=true`) y modo DNS Only (nube gris) si usa Cloudflare (`T04`). |
| Login Authentik exitoso pero `0 workspaces` al estrenar el sistema | Medium | Incluir snippet SQL de 5 líneas en `docs/deploy-dokploy.md` para crear el primer workspace y asignar rol `owner` (`T04`). |
