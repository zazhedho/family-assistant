# Family Assistant

A private assistant backend for personal and shared Spaces, used from WhatsApp through a Hermes agent and from HTTP clients through a JSON API.

[![CI](https://github.com/zazhedho/family-assistant/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/zazhedho/family-assistant/actions/workflows/ci.yml)
[![Quality Gate Status](https://sonarcloud.io/api/project_badges/measure?project=zazhedho_family-assistant&metric=alert_status)](https://sonarcloud.io/summary/new_code?id=zazhedho_family-assistant)
[![Go](https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&logoColor=white)](go.mod)

**What you can do with it**

- Register and link accounts from a WhatsApp DM, with signed sender identity.
- Keep activities and notes in personal and shared Spaces, and search them.
- Create reminders that the backend delivers to the originating WhatsApp chat.
- Schedule fixed or AI-generated WhatsApp messages (opt-in).
- Track household money: accounts, budgets, transfers, reports, and recurring transactions.
- Manage users, roles, permissions, menus, and runtime configuration over an HTTP/JSON API.

Built with Gin, GORM, PostgreSQL, optional Redis, JWT authentication, and permission-first RBAC.

## Contents

- [At a glance](#at-a-glance)
- [Architecture](#architecture)
- [Quick start](#quick-start)
- [Core principles](#core-principles)
  - [Permission-first RBAC](#permission-first-rbac)
  - [Runtime configuration](#runtime-configuration)
- [Project structure](#project-structure)
- [Environment](#environment)
  - [Environment reference](#environment-reference)
  - [Reminder delivery](#reminder-delivery)
  - [Hermes WhatsApp relay](#hermes-whatsapp-relay)
  - [Local PostgreSQL databases](#local-postgresql-databases)
- [WhatsApp and MCP](#whatsapp-and-mcp)
  - [Local Hermes MCP wiring](#local-hermes-mcp-wiring)
  - [Accounts and identity linking](#accounts-and-identity-linking)
  - [Renaming your account](#renaming-your-account)
  - [Shared chats](#shared-chats)
  - [Adding a member by phone](#adding-a-member-by-phone)
  - [Space roles and permissions](#space-roles-and-permissions)
  - [Space editor role](#space-editor-role)
  - [Activities and reminders over MCP](#activities-and-reminders-over-mcp)
- [Scheduled messages](#scheduled-messages)
  - [Scheduled-message configuration](#scheduled-message-configuration)
  - [Private Hermes API profile and zero-tool gate](#private-hermes-api-profile-and-zero-tool-gate)
  - [Troubleshooting AI scheduled messages](#troubleshooting-ai-scheduled-messages)
  - [Fresh install, existing VPS, and rollback](#fresh-install-existing-vps-and-rollback)
  - [Manual staging smoke checks](#manual-staging-smoke-checks)
- [Production deployment](#production-deployment)
  - [Fresh VPS: Docker image and Hermes](#fresh-vps-docker-image-and-hermes)
  - [Updating an existing VPS](#updating-an-existing-vps)
  - [Existing-database steps](#existing-database-steps)
- [Finance](#finance)
- [Main routes](#main-routes)
- [Module seed helper](#module-seed-helper)
- [How to add a new module](#how-to-add-a-new-module)
- [Role management flow](#role-management-flow)
- [Notes](#notes)

## At a glance

| Module | What it does | Key permissions / MCP tools |
| --- | --- | --- |
| Authentication and profile | Login (password or Google), refresh tokens, logout, password reset, optional OTP registration | `POST /api/user/login`, `auth.*` runtime flags |
| Users | Admin user management and impersonation | `users`: `list`, `view`, `create`, `update`, `delete`, `impersonate` |
| Roles and permissions | Roles group permissions; permissions decide access | `roles`, `permissions`, `PermissionMiddleware(resource, action)` |
| Menus | Menu visibility derived from permissions | `menus`, `GET /api/menus/me` |
| Configurations | Runtime values in `app_configs`, changed without restart | `configs`: `list`, `view`, `update` |
| Locations | Province, city, district, and village data with async sync | `locations`: `sync` |
| Sessions | Active session list and revocation (Redis only) | `/api/user/sessions` |
| Media | Upload and owner-controlled delete (`MEDIA_ENABLED=true`) | `POST /api/media`, `DELETE /api/media/:id` |
| WhatsApp identity | Registration, phone-based linking, rename, one-time link codes | `account_register`, `account_link`, `account_rename`, `identity_link`, `identity_revoke` |
| Spaces | Personal and shared Spaces, members, invitations, group binding | `space_*`, `member_*`, `invitation_*` |
| Activities | Notes and event records, with optional reminder in one call | `activity_*`, `feeding_leftover_report` |
| Reminders | Space-scoped reminders, backend-delivered to WhatsApp | `reminder_*`, `complete_reminders` |
| Scheduled messages | Fixed or AI-generated scheduled WhatsApp messages (opt-in) | `scheduled_message_*` |
| Finance | Accounts, categories, transactions, budgets, reports, recurring transactions | `finance`: `list`, `create`, `update`, `delete`, `manage`; `finance_*` |
| Audits | Audit trail for mutations | `audits`: `list`, `view` |

## Architecture

```mermaid
flowchart LR
    U["WhatsApp user"] --> HG["Hermes gateway"]
    HG -->|"signed MCP"| MCP["MCP endpoint /mcp"]
    C["HTTP clients"] -->|"JWT"| API["HTTP API"]
    subgraph FA["Family Assistant backend"]
        MCP --> SVC["Services"]
        API --> SVC
        SVC --> REPO["Repositories"]
        SCH["Schedulers"] --> SVC
    end
    REPO --> PG[("PostgreSQL")]
    SVC -.->|"optional"| RD[("Redis")]
    SCH -->|"WhatsApp relay"| HG
```

PostgreSQL is the source of truth. Redis is optional: it holds sessions, rate limits, the permission cache, and the reminder due-time index. The schedulers run inside the backend process and deliver through the authenticated WhatsApp relay on the Hermes host.

One HTTP request through the layers:

```mermaid
sequenceDiagram
    autonumber
    participant C as Client
    participant RT as Route (Gin)
    participant MW as Middleware
    participant H as Handler
    participant S as Service
    participant R as Repository
    participant DB as PostgreSQL
    C->>RT: GET /api/roles with JWT
    RT->>MW: AuthMiddleware()
    MW->>MW: PermissionMiddleware("roles", "list")
    alt not authenticated or missing permission
        MW-->>C: 401 or 403
    else allowed
        MW->>H: next()
        H->>S: list roles
        S->>R: GetAll(query options)
        R->>DB: SELECT
        DB-->>R: rows
        R-->>S: roles
        S-->>H: result
        H-->>C: 200 JSON
    end
```

Permission checks read from the Redis permission cache when Redis is available, and from the database otherwise. `superadmin` bypasses permission checks.

## Quick start

<details>
<summary><b>Local</b>: run the backend with Go against a local PostgreSQL</summary>

1. Install dependencies. Copy `.env.example` to `.env` and adjust the values. See [Environment](#environment) for the minimum set.
2. Create the local databases described in [Local PostgreSQL databases](#local-postgresql-databases).
3. Apply migrations and start the server:

   ```bash
   go run . -migrate
   ```

   This applies migrations **and starts the server**. It is not a migration-only command.

4. Once the schema is current, start without applying migrations:

   ```bash
   go run . -migrate=false
   ```

</details>

<details>
<summary><b>Docker</b>: run the published image with Docker Compose</summary>

The image is `ghcr.io/zazhedho/family-assistant:latest` and contains the migrations. Create `docker-compose.yml` and `.env` as described in [Fresh VPS: Docker image and Hermes](#fresh-vps-docker-image-and-hermes) (steps 1 and 2), then:

```sh
cd /opt/apps/family-assistant
docker compose pull backend
docker compose up -d backend
curl -f http://127.0.0.1:8086/healthcheck  # vps-amd64 port; use 8080 on oci-arm64
```

With `RUN_MIGRATION=true`, fresh databases migrate on first container start. Check the container logs if startup or migrations fail.

</details>

<details>
<summary><b>Verify</b>: tests, lint, Hermes plugin tests, health check</summary>

Run from the repository root:

```sh
go test ./...
make lint
PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover -s integrations/hermes/family_assistant_identity -p 'test_*.py'
```

Install the linter with `make lint-install` if needed. PostgreSQL integration tests need their own local URLs: `FAMILY_ASSISTANT_TEST_DATABASE_URL` and, for the scheduled-message test, `SCHEDULED_MESSAGE_TEST_DATABASE_URL` (see [Local PostgreSQL databases](#local-postgresql-databases)). Never point either one at the development or production database.

Default health check:

```text
GET /healthcheck
```

</details>

## Core principles

### Permission-first RBAC

Rules:

- `permission` is the runtime source of truth for access control.
- `role` is a label and a way to group permissions.
- `superadmin` is the only exception and bypasses permission checks.
- Menu visibility is derived from permissions, not from manual menu assignment.

In practice:

- Endpoint access is checked by `PermissionMiddleware(resource, action)`.
- `/api/menus/me` is built from the permissions of the current user.
- If a role has at least one permission for a module resource, the menu for that module can appear automatically.
- Parent menus are included automatically when a permitted child menu exists.

### Runtime configuration

Configuration values can be stored in `app_configs` and changed without restarting the service. Use this for external URLs, feature toggles, integration settings, and module-specific runtime configuration.

A typed helper on top of `app_configs` saves services from parsing raw strings: `GetString`, `GetBool`, `GetInt`, `GetDuration`, `IsEnabled`, `DecodeJSON`.

Helper behavior:

- A missing key returns the provided fallback.
- A config with `is_active = false` also returns the fallback.
- Parsing errors are returned only when an active config holds an invalid value.

For feature flags, `is_active` controls whether the stored config overrides the code fallback. The on/off value itself is stored in `value`.

Built-in auth feature flags (seeded by the app config migration):

| Key | Meaning | Seeded state |
| --- | --- | --- |
| `auth.public_registration_enabled` | Enable or disable public self-registration endpoints | active, value `true` |
| `auth.register_otp_enabled` | Require OTP verification for public registration | active, value `false` |
| `auth.password_reset_email_enabled` | Send password reset tokens by email instead of returning a development token in the API response | active, value `false` |

Public registration example:

| Stored config | Result |
| --- | --- |
| missing | allowed, code fallback is `true` |
| `is_active = false` | allowed, config ignored, fallback `true` used |
| `is_active = true`, `value = true` | allowed |
| `is_active = true`, `value = false` | disabled |

## Project structure

```text
family-assistant/
├── infrastructure/
├── internal/
│   ├── domain/
│   ├── dto/
│   ├── cache/
│   ├── handlers/
│   │   ├── http/
│   │   └── mcp/
│   ├── interfaces/
│   ├── repositories/
│   ├── router/
│   └── services/
├── middlewares/
├── migrations/
├── pkg/
├── utils/
└── main.go
```

Each module follows:

```text
route -> handler -> service -> repository -> database
```

Repository convention:

- Use the generic repository in `internal/repositories/generic` for common CRUD and list queries.
- Keep module repository files for custom queries only, such as joins, aggregates, or transactional assignment logic.

Router and audit convention:

- Keep route wiring in `internal/router/router.go`.
- Reuse the router helpers for shared dependencies such as the permission repository, middleware, and audit service.
- For mutation handlers, embed `handlercommon.AuditWriter` instead of writing per-handler audit wrappers.

## Environment

Copy `.env.example` to `.env` and adjust the values.

### Environment reference

<details>
<summary>Required, database, Redis, auth, media, Spaces, and MCP variables</summary>

**Required**

| Name | Required | Meaning |
| --- | --- | --- |
| `APP_NAME` | yes | Application name. |
| `APP_ENV` | yes | Environment, for example `production`. |
| `PORT` | yes | HTTP port (`8080` in the Docker image layout). |
| `DATABASE_URL` | yes, or the `DB_*` parts | Full PostgreSQL connection URL. When empty, the `DB_*` parts below are used. |
| `DB_HOST`, `DB_PORT`, `DB_USERNAME`, `DB_NAME`, `DB_PASS`, `DB_SSLMODE` | when `DATABASE_URL` is empty | Database connection parts. |
| `JWT_KEY` | yes | JWT signing key. Minimum 32 characters; use a random secret in production. |
| `JWT_EXP` | yes | JWT expiry. |
| `PATH_MIGRATE` | yes | Migration source, for example `file://migrations`. |
| `RUN_MIGRATION` | Docker | Set `true` to apply migrations at container start. |

**Redis and caching** (optional but recommended)

| Name | Required | Meaning |
| --- | --- | --- |
| `REDIS_URL`, or `REDIS_HOST`, `REDIS_PORT`, `REDIS_PASSWORD`, `REDIS_DB` | no | Redis for sessions, rate limiting, permission cache, and the reminder index. `REDIS_URL` wins when set; otherwise the host, port, and password variables are used (host defaults to `localhost`, port to `6379`). When any Redis variable is set, the format of `REDIS_URL`, `REDIS_PORT`, and `REDIS_DB` is validated. Use a native `redis://` or TLS `rediss://` URL, not an Upstash REST URL. |
| `PERMISSION_CACHE_TTL` or `PERMISSION_CACHE_TTL_SECONDS` | no | Permission cache TTL (default `5m`). Applies only with Redis; otherwise permission checks read the database. Entries are invalidated after role-permission, permission, user-role, and user-delete changes; the TTL is the fallback when Redis invalidation fails. |

**Locations**

| Name | Required | Meaning |
| --- | --- | --- |
| `LOCATION_SERVICE_BASE_URL` | no | Shared Location Service used for sync/import (default `https://location-service-y7si.onrender.com`; `.env.example` sets `https://location-service.com`). |
| `LOCATION_SERVICE_TIMEOUT_SECONDS` | no | Request timeout (default `20`). |

**Media and storage**

| Name | Required | Meaning |
| --- | --- | --- |
| `MEDIA_ENABLED` | no | `true` registers media routes. Storage stays optional while disabled. Enabling media needs valid MinIO or Cloudflare R2 credentials and an explicit `STORAGE_BASE_URL`. |
| `MEDIA_MAX_FILE_SIZE_MB` | no | Maximum file size (code default `5`; `.env.example` sets `10`; an explicit env value overrides the default). |
| `MEDIA_ALLOWED_CONTENT_TYPES` | no | Accepted MIME types after server-side byte sniffing. Client extensions and `Content-Type` headers are not trusted. |
| `MEDIA_UPLOAD_RATE_LIMIT`, `MEDIA_UPLOAD_RATE_WINDOW_SECONDS` | no | Upload rate limit. Uses Redis when available; without Redis it degrades safely to no distributed rate limit. |

**Auth extras**

| Name | Required | Meaning |
| --- | --- | --- |
| `GOOGLE_CLIENT_ID` or `GOOGLE_CLIENT_IDS` | no | Google login. |
| `SMTP_HOST`, `SMTP_PASS`, `SMTP_FROM`, `SMTP_PORT` | no | Email for register OTP and password reset. When SMTP connection env is set, these are validated. |

**Spaces**

| Name | Required | Meaning |
| --- | --- | --- |
| `MIN_INDEPENDENT_ACCOUNT_AGE` | no | Minimum registration age (default `18`). |
| `SPACE_INVITATION_TTL_SECONDS` | no | Pending invitation expiry (default `259200`). |
| `IDENTITY_LINK_TTL_SECONDS` | no | One-time Hermes identity-link expiry (default `600`). |

**MCP (Hermes)**

| Name | Required | Meaning |
| --- | --- | --- |
| `MCP_ENABLED` | no | Default `false`. Enable it for Hermes. |
| `MCP_ADDR` | no | Default `127.0.0.1:8081`. Use `0.0.0.0:8081` inside Docker with a loopback-only published port. |
| `MCP_SERVER_KEY` | when MCP is enabled | Bearer key that authenticates the Hermes service, not individual users. |
| `MCP_IDENTITY_SECRET` | for WhatsApp deployments | Verifies signed WhatsApp sender, chat, and time context. Must differ from the bearer key. |
| `MCP_PROFILE_HEADER` | no | Default `X-Hermes-Profile`. Signed sender identity takes precedence over this fallback. |

**Schedulers**

Reminder scheduler variables are in [Reminder delivery](#reminder-delivery). Finance scheduler variables are in [Recurring scheduler](#recurring-scheduler). Scheduled-message variables are in [Scheduled-message configuration](#scheduled-message-configuration).

**Integration tests**

| Name | Required | Meaning |
| --- | --- | --- |
| `FAMILY_ASSISTANT_TEST_DATABASE_URL` | for PostgreSQL integration tests | Local `family_assistant_test` database only. |
| `SCHEDULED_MESSAGE_TEST_DATABASE_URL` | for the scheduled-message integration test | Local `scheduled_message_integration_test` database only. |

</details>

### Reminder delivery

Set `REMINDER_SCHEDULER_ENABLED=true` and point `REMINDER_WHATSAPP_BRIDGE_URL` at the authenticated [Hermes WhatsApp relay](#hermes-whatsapp-relay). The backend checks due reminders every 2 minutes by default.

| Scheduler variable | Default | Meaning |
| --- | --- | --- |
| `REMINDER_SCHEDULER_ENABLED` | `false` | Start the reminder delivery worker. |
| `REMINDER_WHATSAPP_BRIDGE_URL` | unset in code; required when enabled; `.env.example` sets `http://127.0.0.1:8765` | Relay URL. |
| `REMINDER_WHATSAPP_BRIDGE_TOKEN` | unset | Shared relay secret. |
| `REMINDER_SCHEDULER_INTERVAL` | `2m` | Poll interval. |
| `REMINDER_SCHEDULER_BATCH_SIZE` | `50` | Batch size. |
| `REMINDER_SCHEDULER_LEASE` | `2m` | Retry lease. |
| `REMINDER_SCHEDULER_DATABASE_FALLBACK_INTERVAL` | `1m` | PostgreSQL polling rate during Redis failures. |
| `REMINDER_SCHEDULER_INDEX_RECONCILE_INTERVAL` | `1h` | Redis index reconciliation. |
| `REMINDER_SCHEDULER_INDEX_BATCH_SIZE` | `1000` | Redis write batches. |

- A reminder created from a WhatsApp DM or group stores that chat as its target. Reminders created outside WhatsApp without a target fall back to the active Hermes identity of the assignee, then the creator.
- Status is `PENDING` before delivery, `SENT` after the bridge accepts the notification, and `COMPLETED` only after a user confirms the task is done.
- Migration `000009` creates the delivery columns, the due-reminder index, and the `PENDING`, `SENT`, `COMPLETED`, `CANCELLED` status constraint. A fresh database needs no manual schema patch.

<details>
<summary>How the scheduler uses Redis and PostgreSQL, and its delivery guarantees</summary>

PostgreSQL is the source of truth. When Redis is available, the scheduler checks the sorted-set index `family-assistant:reminders:due` first and skips PostgreSQL claims when nothing is due. Entries hold reminder IDs and due-time scores, not message bodies. They have no TTL: delivery, cancellation, and completion remove entries explicitly, while startup and hourly reconciliation rebuild pending entries and remove stale ones.

Without Redis, or while the index is degraded, PostgreSQL fallback is rate-limited by `REMINDER_SCHEDULER_DATABASE_FALLBACK_INTERVAL`. It still runs on scheduler ticks: with a `2m` poll and a `1m` fallback setting, checks happen every 2 minutes, not on a separate 1-minute timer. Delivery can wait up to one poll interval plus processing and retries.

The scheduler runs inside the backend process. It needs no separate service, port, Hermes cronjob, or user session. Bridge acceptance marks `SENT`; it does not prove the recipient read the message. A send followed by a failed database update can be retried after the lease expires, so delivery is not guaranteed exactly once.

</details>

### Hermes WhatsApp relay

<details>
<summary>Install the relay that carries reminder and scheduled-message delivery to the Hermes bridge</summary>

Hermes rotates its bridge token whenever it starts a new bridge. The relay reads that token for each request, verifies the bridge's `/auth-proof`, then sends to the local bridge. Both reminder and scheduled-message delivery use this relay.

Install `integrations/hermes/whatsapp_relay/relay.py` as `~/.local/lib/family-assistant/whatsapp-relay.py` on the Hermes host, and install `hermes-wa-relay.service` in `~/.config/systemd/user/`. Create `~/.config/family-assistant/whatsapp-relay.env` with mode `0600`:

```dotenv
WHATSAPP_RELAY_LISTEN_ADDRESS=172.17.0.1
WHATSAPP_RELAY_PORT=2001
WHATSAPP_RELAY_SECRET=<unique-random-secret>
WHATSAPP_BRIDGE_TOKEN_FILE=/home/ubuntu/.hermes/whatsapp/session/.bridge-token
WHATSAPP_BRIDGE_PORT=2000
```

Use the host's actual Docker host-gateway address, Hermes user home, session path, and bridge port. Restrict network access to the relay to trusted Docker clients. If UFW blocks container-to-host traffic, allow the backend Docker subnet to the relay address and port. For example, when the subnet is `172.19.0.0/16` and the relay listens on `172.17.0.1:2001`:

```sh
sudo ufw allow from 172.19.0.0/16 to 172.17.0.1 port 2001 proto tcp comment "Family Assistant WhatsApp relay"
```

Confirm the actual subnet with `docker network inspect` before applying the rule.

In the backend env, set `REMINDER_WHATSAPP_BRIDGE_URL=http://host.docker.internal:2001` and `REMINDER_WHATSAPP_BRIDGE_TOKEN` to the same secret. Run `systemctl --user daemon-reload` and `systemctl --user enable --now hermes-wa-relay.service`, then recreate the backend container to load its env.

Update the installed relay file when the repository version changes, and restart the relay service. If the bridge accepts a message but the response is lost, a retry may send it twice.

</details>

### Local PostgreSQL databases

<details>
<summary>Development and integration-test database names, and the safety rules for test URLs</summary>

Development uses the exact database name `family_assistant`. Integration tests use a separate exact database named `family_assistant_test`. Create both with the credentials from the ignored `.env`, then run the normal migration command against `family_assistant`.

The PostgreSQL integration test accepts only a local host and the exact test database path. Run it with an explicit URL ending exactly in:

```text
FAMILY_ASSISTANT_TEST_DATABASE_URL=postgres://<user>@127.0.0.1:5432/family_assistant_test?sslmode=disable
```

It refuses non-local hosts and any database other than `family_assistant_test`. Keep this URL local and never use it for a development or production database.

The scheduled-message PostgreSQL integration uses a separate `SCHEDULED_MESSAGE_TEST_DATABASE_URL` for the exact local database `scheduled_message_integration_test`. It skips when unset and refuses non-loopback hosts or other database names:

```text
SCHEDULED_MESSAGE_TEST_DATABASE_URL=postgres://<user>@127.0.0.1:5432/scheduled_message_integration_test?sslmode=disable
```

</details>

## WhatsApp and MCP

### Local Hermes MCP wiring

When Hermes runs on the same private network, enable the internal MCP endpoint with `MCP_ENABLED=true` and set a local-only `MCP_SERVER_KEY`. For production WhatsApp identity, also set `MCP_IDENTITY_SECRET` and enable the standalone `integrations/hermes/family_assistant_identity` plugin. The plugin signs the sender identity; the MCP boundary rejects tool calls without a valid signature.

Hermes calls `/mcp` with:

```text
Authorization: Bearer <MCP_SERVER_KEY>
X-Hermes-Profile: <profile fallback; signed plugin identity takes precedence>
X-Hermes-Channel: whatsapp
```

The endpoint is `http://127.0.0.1:8081/mcp` by default. Hermes adds its MCP server prefix to tool names.

| Catalog | Tools |
| --- | --- |
| Base (`SCHEDULED_MESSAGES_ENABLED=false`, finance tables absent) | 29 |
| Plus [scheduled messages](#scheduled-messages) (`SCHEDULED_MESSAGES_ENABLED=true`) | +6 = 35 |
| Plus [finance](#finance) `finance_*` tools (registered only when migration 13 is applied) | +19: 48 with scheduled messages off, 54 with them on (29 + 6 + 19) |

<details>
<summary>The 29 base MCP tools and what each one does</summary>

| Tool | Purpose |
| --- | --- |
| `account_register` | Register with name, birth date, and explicit consent; create the Personal Space and mark the WhatsApp number verified. This is the only registration path (no web UI). Private chat only. |
| `account_link` | Link an existing account whose verified phone number matches the signed WhatsApp number. |
| `account_rename` | Rename the sender's own account (display name only). Private chat only. See [Renaming your account](#renaming-your-account). |
| `identity_link` | Link using a one-time code issued through an authenticated web/API session (in practice admin-assisted). Private chat only. |
| `identity_revoke` | Revoke the current external identity link. |
| `space_create` | Create a shared Space. |
| `space_channel_bind` | Bind the currently verified WhatsApp group to an authorized Space (owner/admin; the Space must be named). |
| `space_list` | List accessible personal/shared Spaces. |
| `space_get_members` | List active members of a Space (names and roles; no emails or internal IDs). |
| `space_update` | Update shared Space details. |
| `space_archive` | Archive a shared Space. |
| `member_update_role` | Change a shared Space member's role, including `space_editor`. |
| `member_remove` | Remove a shared Space member. |
| `invitation_create` | Issue an expiring invitation. Private chat only. |
| `member_add_by_phone` | Add an already-registered person to a shared Space by phone, with a two-step name confirmation. Private chat only. |
| `invitation_accept` | Accept an invitation using its token. |
| `invitation_list` | List pending invitations without exposing their tokens. |
| `invitation_revoke` | Revoke a pending invitation. |
| `activity_create` | Record an activity/note without creating a reminder. |
| `activity_create_with_reminder` | Record an activity and create its reminder in one tool call. |
| `activity_list` | Search note text and list activities with kind/time filters. |
| `activity_update` | Update an activity's kind, note, or event time. |
| `activity_delete` | Soft-delete an activity. |
| `feeding_leftover_report` | Record leftover/finished feeding amounts (the only way to record them). |
| `reminder_create` | Create a reminder, optionally assigned to a member. |
| `reminder_list` | List reminders with status/time filters. |
| `reminder_complete` | Mark the task completed. |
| `reminder_update` | Update a pending reminder's details, schedule, or assignee. |
| `reminder_delete` | Cancel and soft-delete a reminder. |

</details>

Browser and terminal tools belong to Hermes, not to this MCP endpoint. Media upload is HTTP-only; automatic WhatsApp media ingestion is not implemented.

### Accounts and identity linking

- Registration happens only through a WhatsApp DM (`account_register`). There is no web registration UI. WhatsApp-registered accounts have no password, so they cannot log in to the web/API.
- For an existing account whose **verified** phone number matches the current WhatsApp sender, Hermes calls `account_link` first. The account is linked without a password or one-time code.
- `account_link` matches only users whose `users.phone_verified_at` is set. `account_register` marks the WhatsApp number verified. Changing the phone through the profile/user update API clears the verification.
- An account whose phone was never proven over WhatsApp (for example one created through the API or seed) cannot use `account_link`. The admin must confirm ownership before setting `phone_verified_at`.
- If no matching account exists, Hermes asks for the user's name and birth date, explains that the birth date is used for minimum-age validation, shows a confirmation summary, then calls `account_register` once with `consent: true`. Email and password are not requested.
- Replaying the same profile is idempotent and returns the existing account. Underage independent registration is rejected.
- If the WhatsApp number already belongs to an unverified account, `account_register` returns `phone_already_registered` without changing or revealing anything about the other account. The user should contact the admin.
- Registration uses the same name character rules as renaming: names with control or hidden characters, `<` or `>`, or joined emoji sequences are rejected, and stored names are normalized to Unicode NFC.
- `identity_link` is the fallback for a different phone number. It consumes a one-time code issued through an authenticated web/API session (`POST /api/hermes/link-codes`). WhatsApp-only users cannot do that themselves, so in practice it is admin-assisted.
- The signed WhatsApp sender identity is resolved dynamically to the linked user. `X-Hermes-Channel` is kept for audit provenance.
- Space selectors accept an authorized Space UUID or exact user-facing name. In a private chat a blank selector uses the user's Personal Space. Every reminder operation re-authorizes the selected Space and resource.

<details>
<summary>One-time phone verification backfill SQL for existing deployments</summary>

Fresh installs need none. Existing deployments must run this once. It marks a phone verified only when the user has an ACTIVE or REVOKED Hermes WhatsApp identity proving the same number:

```sql
UPDATE users u
SET phone_verified_at = NOW()
WHERE u.phone_verified_at IS NULL
  AND u.deleted_at IS NULL
  AND u.phone IS NOT NULL AND u.phone <> ''
  AND EXISTS (
      SELECT 1 FROM external_identities ei
      WHERE ei.user_id = u.id
        AND ei.provider = 'hermes'
        AND ei.status IN ('ACTIVE','REVOKED')
        AND ei.deleted_at IS NULL
        AND btrim(split_part(ei.external_id, '@', 1)) ~ '^[0-9]+$'
        AND length(regexp_replace(btrim(split_part(ei.external_id, '@', 1)), '^0', '62')) BETWEEN 9 AND 15
        AND regexp_replace(btrim(split_part(ei.external_id, '@', 1)), '^0', '62') = u.phone
  );
```

</details>

### Renaming your account

`account_rename` lets any registered person change the display name of their **own** account, from a private chat only (a group chat is refused with `dm_required`). There is no user or phone argument: the account renamed is always the one linked to the signed WhatsApp identity of the sender, so nobody can rename someone else. An unlinked sender gets `authentication required`.

<details>
<summary>Name rules, impersonation guard, results, and audit behavior</summary>

- Rules: 3 to 100 characters after normalization. The text is cleaned and shown in Title Case. Control, hidden, and invisible characters and `<` `>` are rejected. Emoji are allowed, but joined emoji sequences (family or couple emojis) are not.
- Impersonation guard: a name equal to the name of another active member of any Space the person shares is refused. The comparison ignores case, spacing, invisible characters, Unicode compatibility forms (such as full-width letters), and diacritics and dotless-i look-alikes on Latin letters, so `Jose` and `José` count as the same name. Cross-script look-alikes (for example a Cyrillic letter that resembles a Latin one) are not detected.
- The character rules apply to `account_rename` and to registration. The impersonation guard runs only in `account_rename`. Neither applies to the REST user updates (`PUT /api/user` and `PUT /api/user/:id`), which only strip HTML and apply Title Case.
- A name equal to the current name returns status `unchanged` and writes nothing. A successful change returns `renamed`.
- Validation failures reach the bot with their reason (`invalid input: name ...`) so it can ask for another name.
- Audit: a success event records the before and after names. A failure records only a category. The attempted name is never stored in audit failures or logged.
- The Personal Space label (`<name>'s Space`) is not renamed. Past records show the new name because attribution uses the current account name.
- No migration is needed: only `users.name` (and `updated_at`) changes.

</details>

### Shared chats

Shared chats (groups, threads, and channels) differ from DMs:

- In any verified non-DM chat, a blank `space` selector uses the Space bound to that chat with `space_channel_bind`. If the chat is unbound, the tool fails with "space is required in a group chat that is not bound to a Space", and the assistant should ask which Space to use. Explicit selectors, including Personal, are honored. Activities recorded in a group before group binding existed live in the members' Personal Spaces.
- `account_register`, `account_rename`, `identity_link`, `invitation_create`, and `member_add_by_phone` are refused in non-DM chats with code `dm_required` ("must be done in a private chat"), because their input or output (such as an invitation token) must not enter a shared session.
- Membership outputs (`space_list`, `space_get_members`, `member_update_role`, `member_remove`) omit `user_email`, `user_id`, and `role_id`.
- `space_channel_bind` is registered whether or not scheduled messages are enabled. In a group a blank `space` is refused, so the Space to bind must be named, and only that Space's owners/admins can bind it.

### Adding a member by phone

`member_add_by_phone` adds a person who already has an account to a shared Space immediately, without an invitation to accept. Only an active owner or admin of that Space may use it, and only in a private chat (a group chat is refused with `dm_required`). Bearer invitations (`invitation_create`, `invitation_accept`) still exist for people who have no account yet.

<details>
<summary>Preconditions, two-step confirmation, roles, audit rows, and failure codes</summary>

- The person must already be registered: after the owner approves them in Hermes, they DM the bot and answer the registration questions (`account_register`). The number is matched only against a verified phone of a live account. No migration and no token are involved.
- Two steps, enforced by the backend. A call without `confirm_name` only previews: nothing is written, and it returns the person's display name, the Space, the role, and the last three digits of the number. The assistant shows that to the owner. After an explicit yes it calls again with `confirm_name` set to exactly that display name (trimmed, case-insensitive). A missing or mismatched name is a validation error and adds nobody.
- `role_name` is `space_member` (default), `space_viewer`, `space_admin`, or `space_editor`; never `space_owner`.
- In a private chat always pass `space` (the shared Space's name or UUID). A blank `space` selects the sender's Personal Space, which is never shared, and fails with `not found`. So `not found` with a blank `space` does not mean the person is unregistered.
- Audit rows hold IDs only (Space, actor, target user, role). Successful previews are audited too. The phone number and display name are never stored in audit rows or logs.
  - A successful add is stored with `action = 'create'`, `resource = 'space_member'`, and message "Added space member by phone".
  - The code writes the preview as `member_preview`, but the audit service humanizes the action, so the row says `member preview`. Query previews with `action = 'member preview' AND resource = 'space_member'` and adds with `action = 'create' AND resource = 'space_member'`.
  - Failed adds (including an existing member) are recorded with `action = 'create'` and an `error_message` category. An existing member is `internal`, as for invitation accept.
- Accepted exposure: any user who owns a shared Space can resolve a verified phone number to a display name. This is accepted for a household deployment gated by the Hermes allowlist, and previews are audited.
- Failures: `not found` means a wrong number, a person who has not registered yet, or a blank `space` in a private chat. `conflict` means the person is already a member of the Space.

</details>

### Space roles and permissions

Mutation permissions are enforced against the selected Space membership.

| Role | Can do |
| --- | --- |
| `space_owner`, `space_admin` | Manage shared Space membership and invitations. Update, complete, or delete any reminder. |
| `space_editor` | Update any activity or reminder in its Space, including feeding reports. Delete only activities it created. Cannot delete reminders. Same completion rules as members. |
| `space_member` | Update or remove activities it created. Create reminders, and complete reminders assigned to it or created by it. Cannot update or delete reminders. |
| `space_viewer` | Read-only. |

Owners and admins can manage shared Space membership and invitations; members can only update or remove activities they created and cannot update or delete reminders. Viewers are read-only.

Space archive, member removal, invitation revoke, identity revoke, and reminder or activity deletion use lifecycle-safe soft-delete/revoke state changes. Historical audit records stay available, while normal list tools hide removed rows.

### Space editor role

Space owners and admins assign `space_editor` with `member_update_role` or when adding a member. Migration 000008 seeds these permissions for fresh installs. Existing databases must apply the SQL below directly, because completed migrations do not run again. Existing members are not reassigned.

<details>
<summary>SQL for existing databases: add the completion permission and the space_editor grants</summary>

This transaction adds the completion permission, copies the other `space_member` permissions to `space_editor` (including finance permissions when enabled), then sets the reminder permissions:

```sql
BEGIN;

INSERT INTO roles (id, name, display_name, description, is_system)
VALUES (
    '11111111-1111-4111-8111-000000000005',
    'space_editor',
    'Space Editor',
    'Member access with cross-member activity and reminder updates',
    TRUE
)
ON CONFLICT (name) DO UPDATE SET
    display_name = EXCLUDED.display_name,
    description = EXCLUDED.description,
    is_system = EXCLUDED.is_system,
    deleted_at = NULL,
    updated_at = CURRENT_TIMESTAMP;

INSERT INTO permissions (id, name, display_name, resource, action)
VALUES (
    '33333333-3333-4333-8333-000000000034',
    'complete_reminders',
    'Complete Reminders',
    'reminders',
    'complete'
)
ON CONFLICT (name) DO UPDATE SET
    display_name = EXCLUDED.display_name,
    resource = EXCLUDED.resource,
    action = EXCLUDED.action,
    deleted_at = NULL,
    updated_at = CURRENT_TIMESTAMP;

INSERT INTO role_permissions (id, role_id, permission_id)
SELECT md5('space-rbac:' || editor.name || ':' || p.name)::uuid, editor.id, p.id
FROM roles editor
JOIN roles member ON member.name = 'space_member' AND member.deleted_at IS NULL
JOIN role_permissions member_permissions ON member_permissions.role_id = member.id
JOIN permissions p ON p.id = member_permissions.permission_id AND p.deleted_at IS NULL
WHERE editor.name = 'space_editor' AND editor.deleted_at IS NULL
ON CONFLICT DO NOTHING;

INSERT INTO role_permissions (id, role_id, permission_id)
SELECT md5('space-rbac:' || editor.name || ':' || p.name)::uuid, editor.id, p.id
FROM roles editor
JOIN permissions p ON p.name = 'update_reminders' AND p.resource = 'reminders' AND p.deleted_at IS NULL
WHERE editor.name = 'space_editor' AND editor.deleted_at IS NULL
ON CONFLICT DO NOTHING;

INSERT INTO role_permissions (id, role_id, permission_id)
SELECT md5('space-rbac:' || r.name || ':' || p.name)::uuid, r.id, p.id
FROM roles r
JOIN permissions p ON p.name = 'complete_reminders' AND p.resource = 'reminders' AND p.deleted_at IS NULL
WHERE r.name IN ('space_owner', 'space_admin', 'space_member', 'space_editor') AND r.deleted_at IS NULL
ON CONFLICT DO NOTHING;

DELETE FROM role_permissions rp
USING roles r, permissions p
WHERE rp.role_id = r.id
  AND rp.permission_id = p.id
  AND (
      (r.name = 'space_member' AND p.name IN ('update_reminders', 'delete_reminders'))
      OR (r.name = 'space_editor' AND p.name = 'delete_reminders')
  );

COMMIT;
```

</details>

### Activities and reminders over MCP

<details>
<summary>Searching activities, creating an activity with a reminder, and reminder replace keys</summary>

**Searching activities.** For requests such as "find Zeia's milk notes from yesterday", use `activity_list` with optional `search` and event-time bounds in RFC3339:

```json
{
  "space": "Family",
  "search": "susu Zeia",
  "from": "2026-09-29T00:00:00+07:00",
  "to": "2026-09-29T23:59:59.999999+07:00",
  "limit": 20
}
```

- `search` matches a literal substring in `note`, case-insensitively. It is not semantic or fuzzy search.
- Leading and trailing whitespace is ignored. `%`, `_`, and backslashes are literal characters, not wildcards.
- An omitted or blank search keeps the normal list behavior.
- It combines with `kind`, `from`, `to`, and `limit` within the selected authorized Space, excluding deleted activities.
- Results are ordered by event time, newest first. The default limit is 50 and the maximum is 100.

**Activity with a reminder.** Use `activity_create_with_reminder` instead of separate `activity_create` and `reminder_create` calls:

```json
{
  "activity": {"space": "Family", "kind": "diaper", "note": "Changed diaper"},
  "reminder": {"title": "Check diaper", "after_minutes": 240}
}
```

- Omitting `activity.occurred_at` uses the trusted signed WhatsApp message time. For a user-specified event time, supply an explicit RFC3339 timestamp with its timezone offset.
- Supply exactly one of `reminder.after_minutes` (positive integer) or `reminder.scheduled_at` (RFC3339). Relative minutes are calculated by the backend from the resolved activity time, not the model's session date.
- The result is `created` or `partial_success`. This is not an all-or-nothing transaction: if reminder creation fails after the activity is saved, the result contains the activity and `reminder_error`. Do not repeat the whole call blindly; create or retry only the missing reminder after checking the result.

**Reminder replace key.** `reminder_create` accepts `replace_key`, and `activity_create_with_reminder` accepts `reminder.replace_previous`. A new reminder cancels older pending reminders with the same key in the same Space; the latest event by `scheduled_at` wins. Plain reminders and milk-leftover reminders are unaffected. Fresh installs get the column and index from migration 000009. Existing databases need the manual SQL in [Existing-database steps](#existing-database-steps).

</details>

## Scheduled messages

`SCHEDULED_MESSAGES_ENABLED` defaults to `false`. While disabled, the scheduled-message worker and the six tools below are absent; the 29 base tools (including `space_channel_bind`), the 19 `finance_*` tools when migration 13 is applied, and the reminder lane are unaffected. Apply migration 12 before enabling the feature. Fixed messages do not need an AI generator; AI-generated content does.

| Tool | Purpose |
| --- | --- |
| `scheduled_message_targets` | List eligible recipients and bound groups in a Space. |
| `scheduled_message_create` | Create a fixed-content or AI-generated schedule. |
| `scheduled_message_list` | List schedules and, for one selected schedule, delivery history. |
| `scheduled_message_update` | Update an active schedule's content, recurrence, timezone, or next start. |
| `scheduled_message_cancel` | Cancel a DM schedule as its creator, or cancel as an authorized Space owner/admin. |
| `scheduled_message_unsubscribe` | Let the authenticated recipient unsubscribe their membership from a schedule. |

### Scheduled-message configuration

<details>
<summary>All SCHEDULED_MESSAGES_* settings with defaults and limits</summary>

| Setting | Default | Notes |
| --- | --- | --- |
| `SCHEDULED_MESSAGES_ENABLED` | `false` | Registers the six tools and starts this worker when enabled. |
| `SCHEDULED_MESSAGES_GENERATOR_URL` | unset | Optional. For AI schedules, use the private profile's full `/v1/chat/completions` URL. A bare endpoint is accepted only for a verified dedicated isolated profile instance; prefer the named profile route. |
| `SCHEDULED_MESSAGES_GENERATOR_KEY` | unset | Secret; required together with the URL. Leave blank for fixed-only schedules. |
| `SCHEDULED_MESSAGES_GENERATOR_MODEL` | `scheduled-messages` | Request model name. The named Hermes profile is the isolation boundary, not this value. |
| `SCHEDULED_MESSAGES_GENERATOR_TIMEOUT` | `30s` | Maximum generator request time; must be positive. |
| `SCHEDULED_MESSAGES_GENERATOR_MAX_RESPONSE_BYTES` | `65536` | Maximum response body read; must be positive. |
| `SCHEDULED_MESSAGES_MAX_OUTPUT_BYTES` | `2000` | Generator output bound in bytes; must be positive. |
| `SCHEDULED_MESSAGES_GENERATION_MAX_RETRIES` | `3` | Accepted range: 0–3 retries after the initial attempt. |
| `SCHEDULED_MESSAGES_GENERATION_RETRY_BACKOFF` | `1m` | Delay between generation retries; must be non-negative. |
| `SCHEDULED_MESSAGES_DELIVERY_MAX_RETRIES` | `3` | Accepted range: 0–3 retries after the initial attempt. |
| `SCHEDULED_MESSAGES_DELIVERY_RETRY_BACKOFF` | `1m` | Delay between delivery retries; must be non-negative. |
| `SCHEDULED_MESSAGES_LEASE` | `2m` | Must exceed generator timeout plus 10s bridge timeout and 15s processing margin. |
| `SCHEDULED_MESSAGES_BATCH_SIZE` | `10` | Must be positive and no greater than concurrency. |
| `SCHEDULED_MESSAGES_CONCURRENCY` | `10` | Maximum concurrent scheduled-message deliveries; must be positive. |
| `SCHEDULED_MESSAGES_MAX_TEXT_BYTES` | `2000` | Maximum scheduled text size in bytes; must be positive. |
| `SCHEDULED_MESSAGES_MAX_LIST_ROWS` | `100` | Maximum list/history result size; must be 1–100. |

The worker shares `REMINDER_SCHEDULER_INTERVAL` and the database-fallback, index-reconciliation, and index-batch settings from [Reminder delivery](#reminder-delivery). Scheduled delivery uses `SCHEDULED_MESSAGES_BATCH_SIZE`; `REMINDER_SCHEDULER_BATCH_SIZE` still applies to reminders. Scheduled messages require `REMINDER_WHATSAPP_BRIDGE_URL` even when the separate `REMINDER_SCHEDULER_ENABLED` reminder worker stays off.

</details>

### Private Hermes API profile and zero-tool gate

<details>
<summary>Five steps to set up an isolated generator profile, verify it exposes zero tools, and enable the feature</summary>

This flow uses the VPS gateway with `gateway.multiplex_profiles: true`. Its shared API listener belongs to `default`. The generator is selected by the `/p/scheduled-messages/` route and has its own key. The request's `model` value does not select or isolate a profile.

1. Keep `SCHEDULED_MESSAGES_ENABLED=false` and apply migration 12 before activation. Create a fresh profile without cloning another profile:

   ```sh
   hermes profile create scheduled-messages --no-skills --no-alias
   install -d -m 700 /root/.hermes/profiles/scheduled-messages/workspace
   chmod 700 /root/.hermes/profiles/scheduled-messages
   ```

   Merge these settings into the new profile's `config.yaml`. Configure a model available to your provider; the scheduled-messages generator profile on the OCI VPS uses `openai-codex` with `gpt-6.1-sol` (the default profile uses `gpt-6-luna`):

   ```yaml
   model:
     provider: openai-codex
     default: gpt-6.1-sol
   platform_toolsets:
     api_server: []
   agent:
     disabled_toolsets:
       [web, browser, terminal, file, code_execution, vision, video, image_gen,
        video_gen, x_search, tts, stt, skills, todo, kanban, memory, context_engine,
        session_search, connections, clarify, delegation, cronjob, yuanbao,
        computer_use, a2a]
   memory:
     memory_enabled: false
     user_profile_enabled: false
   mcp_servers: {}
   plugins:
     enabled: []
   terminal:
     cwd: /root/.hermes/profiles/scheduled-messages/workspace
   ```

   Do not clone private SOUL, memory, history, skills, messaging adapters, or MCP configuration. Profiles are not filesystem sandboxes; restrict the profile home to the service administrator. Hermes shares Codex OAuth through its supported profile authentication mechanism; do not copy `auth.json`. Other providers may need setup inside this profile. Hermes can keep its mandatory public `hermes-agent` builtin even with `--no-skills`; the `skills` toolset must stay disabled, and no custom or private skills should be installed.

2. Generate **two different API keys** on the VPS, for example by running `openssl rand -hex 32` twice. In the default profile's `.env`, configure the shared listener with the first key:

   ```dotenv
   API_SERVER_ENABLED=true
   API_SERVER_HOST=127.0.0.1
   API_SERVER_PORT=8643
   API_SERVER_KEY=<listener-key>
   ```

   Merge `api_server: []` into the default profile's existing `platform_toolsets` map as well; preserve its WhatsApp selection. In `/root/.hermes/profiles/scheduled-messages/.env`, use the second key:

   ```dotenv
   API_SERVER_ENABLED=true
   API_SERVER_KEY=<generator-profile-key>
   ```

   Restrict both files to mode `600`. Named profiles use the shared listener; their own host/port settings do not create another listener. Only the generator key is shared with the backend. Keep the listener key separate from the generator key, `MCP_SERVER_KEY`, and the identity HMAC secret.

3. Add this location inside the existing host-only Nginx server that fronts the WhatsApp bridge (on `oci-arm64`, `172.17.0.1:2000`; on `vps-amd64`, `172.24.0.1:3011`; see the Hermes bridge proxy in [step 3 of the fresh VPS setup](#fresh-vps-docker-image-and-hermes)), before its `location /`. Without it, the bridge answers `/p/scheduled-messages/...` with `404 Cannot POST` and every AI schedule fails generation:

   ```nginx
   location /p/scheduled-messages/ {
       proxy_http_version 1.1;
       proxy_set_header Host 127.0.0.1:8643;
       proxy_pass http://127.0.0.1:8643;
       proxy_read_timeout 45s;
   }
   ```

   Preserve the existing `/` proxy to the bridge. Use your actual Docker gateway address and port if they differ. Validate and reload Nginx, then restart the multiplexed gateway:

   ```sh
   nginx -t
   systemctl reload nginx
   hermes gateway restart
   ss -ltn 'sport = :8643'
   ```

   Port `8643` must listen on `127.0.0.1`. The Nginx listener must stay on the private Docker gateway address. No public API port is needed.

4. Verify capabilities before enabling the backend. Using the generator profile key in a temporary shell variable `FA_GENERATOR_KEY`, run:

   ```bash
   set -euo pipefail
   read -r -s -p 'Generator API key: ' FA_GENERATOR_KEY
   printf '\n'
   curl -fsS -H "Authorization: Bearer ${FA_GENERATOR_KEY}" \
     http://127.0.0.1:8643/p/scheduled-messages/v1/toolsets \
     | jq -e '(.data // .) | type == "array" and all(.[]; .enabled != true or (.tools | length) == 0)'
   read -r -s -p 'Listener API key: ' FA_LISTENER_KEY
   printf '\n'
   curl -fsS -H "Authorization: Bearer ${FA_LISTENER_KEY}" \
     http://127.0.0.1:8643/v1/toolsets \
     | jq -e '(.data // .) | type == "array" and all(.[]; .enabled != true or (.tools | length) == 0)'
   test "$(curl -sS -o /dev/null -w '%{http_code}' \
     -H "Authorization: Bearer ${FA_LISTENER_KEY}" \
     http://127.0.0.1:8643/p/scheduled-messages/v1/toolsets)" = 401
   test "$(curl -sS -o /dev/null -w '%{http_code}' \
     -H "Authorization: Bearer ${FA_GENERATOR_KEY}" \
     http://127.0.0.1:8643/v1/toolsets)" = 401
   hermes -p scheduled-messages tools list --platform api_server
   hermes -p scheduled-messages skills list
   unset FA_GENERATOR_KEY FA_LISTENER_KEY
   ```

   Both API checks must return `true`: **enabled** toolsets must expose zero concrete tools. Disabled catalog entries can still list their registered tools. Confirm no MCP servers, active plugins, private skills, or memory stores were configured. The essential public builtin can appear in the skill inventory. Some Hermes versions return `500` from `/v1/skills`; that failure does not verify skill isolation, so also inspect the profile inventory and configuration above. A listener key used on the named route, or a generator key used on `/v1/...`, must return `401`. Repeat the capability checks after a Hermes or profile update.

5. In `/opt/apps/family-assistant/.env`, configure the same generator profile key. The bridge proxy port `2000` below is the `oci-arm64` value; on `vps-amd64` use the `3011` proxy instead:

   ```dotenv
   SCHEDULED_MESSAGES_ENABLED=false
   SCHEDULED_MESSAGES_GENERATOR_URL=http://host.docker.internal:2000/p/scheduled-messages/v1/chat/completions
   SCHEDULED_MESSAGES_GENERATOR_KEY=<generator-profile-key>
   SCHEDULED_MESSAGES_GENERATOR_MODEL=scheduled-messages
   ```

   Verify the private proxy from the backend container. Run these Bash commands on the VPS; `jq` runs on the host and `wget` runs inside the backend image:

   ```bash
   set -euo pipefail
   cd /opt/apps/family-assistant
   read -r -s -p 'Generator API key: ' FA_GENERATOR_KEY
   printf '\n'
   export FA_GENERATOR_KEY
   export FA_BRIDGE_PROXY=http://host.docker.internal:2000
   docker compose exec -T -e FA_GENERATOR_KEY -e FA_BRIDGE_PROXY backend sh -c \
     'wget -qO- -T 30 --header "Authorization: Bearer $FA_GENERATOR_KEY" \
       "$FA_BRIDGE_PROXY/p/scheduled-messages/v1/toolsets"' \
     | jq -e '(.data // .) | type == "array" and all(.[]; .enabled != true or (.tools | length) == 0)'
   time docker compose exec -T -e FA_GENERATOR_KEY -e FA_BRIDGE_PROXY backend sh -c \
     'wget -qO- -T 30 --header "Authorization: Bearer $FA_GENERATOR_KEY" \
       --header "Content-Type: application/json" \
       --post-data '\''{"model":"scheduled-messages","messages":[{"role":"user","content":"Write one short, friendly greeting. Return only the greeting."}],"stream":false}'\'' \
       "$FA_BRIDGE_PROXY/p/scheduled-messages/v1/chat/completions"' \
     | jq -e '.choices[0] | .finish_reason == "stop" and (.message.content | type == "string" and length > 0) and ((.message.tool_calls // []) | length == 0)'
   unset FA_GENERATOR_KEY FA_BRIDGE_PROXY
   ```

   Both checks must return `true`. The generation request must finish within `SCHEDULED_MESSAGES_GENERATOR_TIMEOUT`; adjust the example's 30-second client limit if that timeout differs. This does not send a WhatsApp message. After the migration, capability, authentication, and connectivity checks pass, change `SCHEDULED_MESSAGES_ENABLED=true` and recreate the backend:

   ```bash
   set -euo pipefail
   cd /opt/apps/family-assistant
   docker compose up -d backend
   curl -f http://127.0.0.1:8086/healthcheck  # vps-amd64 port; use 8080 on oci-arm64
   hermes mcp test family_assistant
   ```

   Verify the MCP catalog now has all 35 tools (54 when migration 13 is also applied, which adds the 19 `finance_*` tools) and the scheduled-message worker started. Use your configured MCP server name if it differs from `family_assistant`. The Hermes connection test must succeed: raw `tools/list` returning 35 entries (54 with finance) does not prove the client accepts their schemas. If discovery fails, disable the lane and restore the base catalog (29 tools, 48 with finance) before investigating the reported error. Restart or reconnect Hermes if it cached the earlier base catalog, then repeat the connection test. To disable the lane, set the flag back to `false` and recreate the backend; keep migration 12 and its history tables.

The API server keys, the default profile's `api_server: []` toolset entry, and the Nginx location live on the host and are never created or copied by a deployment. When moving to a new server, repeat steps 1–5 and their verification before enabling AI schedules.

The standalone `family_assistant_identity` plugin is updated separately from the backend image. Follow [Updating an existing VPS](#updating-an-existing-vps) when its files change, then verify signed tool-name handling; it recognizes the MCP server prefix generically.

Official references: [Hermes API server](https://hermes-agent.nousresearch.com/docs/user-guide/features/api-server/), [profiles](https://hermes-agent.nousresearch.com/docs/user-guide/profiles), and [toolsets](https://hermes-agent.nousresearch.com/docs/reference/toolsets-reference). Repository integration tests do not configure a live Hermes profile; the authenticated empty-tools and private connectivity checks are deployment gates.

</details>

### Troubleshooting AI scheduled messages

An AI schedule whose deliveries end `SKIPPED` with `failure_category = generation_failed` (generation attempts at the retry limit, zero delivery attempts) never got content from the generator. Fixed-text schedules are unaffected. The backend logs the cause on each attempt as `scheduled message generation failed: schedule <id> delivery <id> attempt <n>: <reason>`:

| Log reason | Cause |
| --- | --- |
| `hermes returned HTTP 404` | The Nginx bridge proxy has no `/p/scheduled-messages/` location, so the WhatsApp bridge answers `Cannot POST`; or the Hermes API server is not running (`ss -ltn 'sport = :8643'` must show `127.0.0.1:8643`). |
| `hermes returned HTTP 401` | The scheduled-messages profile's `API_SERVER_KEY` differs from `SCHEDULED_MESSAGES_GENERATOR_KEY`. |
| `hermes request failed` | The proxy is unreachable from the container, or the request exceeded `SCHEDULED_MESSAGES_GENERATOR_TIMEOUT`. |

### Fresh install, existing VPS, and rollback

- **Fresh install:** apply all migrations through 12 with `SCHEDULED_MESSAGES_ENABLED=false`. Keep the flag off until the private profile and zero-tool gate are verified.
- **Existing VPS:** take the normal database backup, apply migration 12 up using the current migration process while the feature stays off, deploy the compatible backend, and confirm the migration completed before profile verification and flag activation.
- **Enable** only after the profile-specific API key, private route, configured model, and zero concrete tools in enabled API toolsets have been checked. Restart or redeploy with the flag set to `true`. Leave the generator URL and key blank if only fixed messages are needed.
- **Rollback:** set `SCHEDULED_MESSAGES_ENABLED=false` and restart or redeploy. Keep the additive schema in place; do not run migration 12 down in production.

### Manual staging smoke checks

<details>
<summary>Staging checklist for DM, group, AI, unsubscribe, and retry behavior</summary>

Use only consenting staging or test recipients and a non-production group.

From the intended WhatsApp group, an authorized Space owner/admin first calls `space_channel_bind` for that Space. `scheduled_message_targets` returns eligible member and group IDs, which creation uses instead of raw phone numbers or group JIDs. A creator can edit their own group schedule; group cancellation requires a Space owner/admin. A DM recipient can call `scheduled_message_unsubscribe` to stop their schedule; this terminal choice cannot be undone by an ordinary update.

- Schedule a one-shot fixed DM and a fixed group message; verify accepted delivery and history.
- Schedule a daily AI DM; verify it uses the named profile and stays within the 2000-byte text limit.
- Unsubscribe the recipient before the due time; verify the delivery is cancelled and not sent.
- Verify an ordinary group creator cannot cancel even their own group schedule, while a Space owner/admin can.
- Force four generator failures: a one-shot schedule should become `FAILED`, and a recurring occurrence should become `SKIPPED`, after the initial attempt plus three retries.
- Separately force four bridge send failures and verify the delivery retry budget and terminal state. Confirm an existing reminder still delivers through the unchanged reminder lane.

</details>

## Production deployment

Each VPS needs Docker Compose, Nginx, Hermes, and PostgreSQL, and optionally Redis. PostgreSQL is either the host's own server (as on `oci-arm64`) or a managed one such as Neon with TLS. The application repository does not need to be cloned on the VPS.

- GitHub Actions builds `ghcr.io/<owner>/family-assistant:latest` from changes on `main`, then deploys the target's Compose file (`docker-compose.yml` on `vps-amd64`; `compose.yaml` on `oci-arm64`).
- Set the GitHub Actions `Production` secrets `VPS_HOST`, `VPS_USER`, and `VPS_SSH_KEY` for the legacy `vps-amd64` target, and `OCI_VPS_HOST`, `OCI_VPS_USER`, and `OCI_VPS_SSH_KEY` for `oci-arm64`.
- Each target must have its own `/opt/apps/family-assistant/.env` provisioned before deployment. The workflow never copies environment files between VPSes or modifies the target `.env`.
- Grant each VPS access to the GHCR package if it is private.
- README and Hermes plugin changes alone do not trigger an image build or deploy.

### Fresh VPS: Docker image and Hermes

<details>
<summary>Steps 1–8 for a fresh server: Compose file, .env and database, Hermes and bridge proxy, backend start, identity plugin, Hermes config, admin profile, gateway verification</summary>

Follow steps 1–8 in order. Commands run on the VPS as the service administrator (`root` in this guide), except the explicitly labelled plugin copy commands, which run from a checkout on your deployment workstation. Do not copy this server's credentials or WhatsApp session to another server.

**Before step 1:**

- Install Docker Engine with the Compose plugin using the [official OS-specific instructions](https://docs.docker.com/engine/install/), and install Nginx, curl, and OpenSSL with the VPS package manager.
- Verify `docker compose version` and `nginx -v`. Create the application and log directories with `mkdir -p /opt/apps/family-assistant /var/log/apps/family-assistant`.
- Provision a PostgreSQL database and obtain its TLS connection settings. Redis is optional; provision it only if you want the cache and index features.
- Make sure the backend image has been published. For a private GHCR package, run `docker login ghcr.io -u <github-user>` on the VPS and enter a token with package-read permission at the password prompt, never in a committed file.
- Generate separate values for `JWT_KEY`, `MCP_SERVER_KEY`, and `MCP_IDENTITY_SECRET` (for example, run `openssl rand -hex 32` separately for each). The MCP bearer key and identity HMAC secret must not be the same.

**1. Compose file.** This step and its example use the legacy `vps-amd64` layout: create `/opt/apps/family-assistant/docker-compose.yml`, which publishes ports `8086` and `8087`. On `oci-arm64` the deploy workflow installs the repository's `compose.yaml` instead (ports `8080` and `1000`, `host.docker.internal` mapped to `host-gateway`). This is the image-only layout; replace the Docker gateway address if the server uses a different network:

```yaml
services:
  backend:
    image: ghcr.io/zazhedho/family-assistant:latest
    container_name: family-assistant-backend
    env_file:
      - .env
    ports:
      - "127.0.0.1:8086:8080"
      - "127.0.0.1:8087:8081"
    extra_hosts:
      - "host.docker.internal:172.24.0.1"
    restart: unless-stopped
    logging:
      driver: json-file
      options:
        max-size: 10m
        max-file: "3"
    environment:
      TZ: Asia/Jakarta
    volumes:
      - /var/log/apps/family-assistant:/var/log/family-assistant
```

**2. Environment and database.** Create `/opt/apps/family-assistant/.env` from [`.env.example`](.env.example) and restrict it to the service administrator (`chmod 600`). Set at least `APP_NAME`, `APP_ENV=production`, `PORT=8080`, the database connection settings (`DATABASE_URL`, or the `DB_*` parts; Neon requires TLS), `JWT_KEY`, `JWT_EXP`, `PATH_MIGRATE=file://migrations`, and `RUN_MIGRATION=true`. The image contains the migrations. For Hermes, set:

```dotenv
MCP_ENABLED=true
MCP_ADDR=0.0.0.0:8081
MCP_SERVER_KEY=<random bearer key>
MCP_IDENTITY_SECRET=<different random HMAC secret>
REMINDER_SCHEDULER_ENABLED=true
# Relay URL as used on oci-arm64 (relay port 2001)
REMINDER_WHATSAPP_BRIDGE_URL=http://host.docker.internal:2001
REMINDER_WHATSAPP_BRIDGE_TOKEN=<relay-secret>
REMINDER_SCHEDULER_INTERVAL=2m
```

Set Redis variables only when Redis is available. Keep `MCP_SERVER_KEY`, `MCP_IDENTITY_SECRET`, `JWT_KEY`, and database credentials out of Git. Fresh databases migrate on first container start; no manual SQL patch is needed.

The relay URL is target-specific. On `oci-arm64` (the example above), use `http://host.docker.internal:2001` with the authenticated [Hermes WhatsApp relay](#hermes-whatsapp-relay). Keep each VPS's database, Redis, and other environment values in that VPS's own `.env`; deployment checks for the file but never copies or rewrites it.

**OCI host database.** On the OCI host, Family Assistant uses the host's PostgreSQL through `host.docker.internal:5432`, with a dedicated database and login role:

- PostgreSQL listens on loopback and the Docker host gateway.
- UFW permits port 5432 only from the application's Docker subnet.
- A matching `hostssl` rule in `pg_hba.conf` limits that subnet to the application database and role.
- The OCI `.env` leaves `DATABASE_URL` commented and sets `DB_HOST=host.docker.internal`, `DB_PORT=5432`, `DB_NAME=family_assistant`, the dedicated `DB_USERNAME` and `DB_PASS`, and `DB_SSLMODE=require`.
- Check the actual gateway and subnet when recreating this setup on another host.

> [!WARNING]
> No automatic PostgreSQL backup is configured on the OCI host. A one-time backup under `/var/backups/family-assistant/` on the same VPS, and a retained Neon copy, hold only older data and do not include later writes.

**3. Hermes and the bridge proxy.** Install and configure Hermes on the host, not inside the backend container:

```sh
curl -fsSL https://hermes-agent.nousresearch.com/install.sh | bash
```

Follow the installer's PATH instructions or open a new login shell, then run:

```sh
hermes --version
hermes setup
hermes model
```

In the model picker, select **ChatGPT or Codex Subscription** for the `openai-codex` provider. Open its device-login URL in your own browser, enter the displayed code, and authorize your account. No browser or Codex CLI installation on the VPS is needed. Select a tool-capable model from your account's live catalog. The default (WhatsApp) profile on the current VPS uses `gpt-6-luna`; availability depends on the account and provider, so do not force an unavailable model ID. For another provider, configure its credentials through the picker. See [Hermes provider setup](https://hermes-agent.nousresearch.com/docs/integrations/providers).

Verify the selection and start one CLI conversation before adding WhatsApp:

```sh
hermes config get model.provider
hermes config get model.default
hermes
```

Inside that CLI conversation, use `/reasoning max --global` for the project's preferred effort, then `/reasoning` to verify it and `/exit` to leave. Higher effort can increase latency; use a supported lower setting if preferred. A stored config value alone does not prove runtime effort: some Hermes versions warn that `agent.reasoning_effort` is unrecognized. Verify `/reasoning` again from WhatsApp after gateway setup.

If web or browser tools are needed, configure their providers with `hermes setup tools`; enabling a toolset does not provide missing API keys or a browser runtime. Do not enable terminal or file tools on the default WhatsApp profile during the wizard. The explicit allowlist in step 6 is the intended policy. The official [installation guide](https://hermes-agent.nousresearch.com/docs/getting-started/installation) covers installer and PATH troubleshooting.

Pair a **dedicated bot number** using `hermes whatsapp`: scan the QR from that number's WhatsApp Linked Devices screen. Only the default profile owns this session. Do not start a second gateway for the same bot number. Install and start the background gateway only after step 7.

**Legacy `vps-amd64` target:** the WhatsApp bridge listens on host loopback port `3010`, and the backend container reaches it through a host-only Nginx proxy on `3011`. Create the Compose network with `docker compose create backend`, then find its gateway with `docker network inspect family-assistant_default`. Use that address in both `extra_hosts` above and the Nginx `listen` directive. Save this server block as `/etc/nginx/conf.d/family-assistant-hermes-bridge.conf`:

```nginx
# vps-amd64 only
server {
    listen 172.24.0.1:3011;
    server_name _;
    # AI scheduled-message generator (Hermes API server); see the generator setup.
    location /p/scheduled-messages/ {
        proxy_http_version 1.1;
        proxy_set_header Host 127.0.0.1:8643;
        proxy_pass http://127.0.0.1:8643;
        proxy_read_timeout 45s;
    }
    location / {
        proxy_http_version 1.1;
        proxy_set_header Host 127.0.0.1:3010;
        proxy_pass http://127.0.0.1:3010;
    }
}
```

On `vps-amd64`, keep `3011` bound to the Docker gateway, and keep `3010`, `8086`, and `8087` off public interfaces. Test Nginx with `nginx -t`, then reload it with `systemctl reload nginx`.

**`oci-arm64` target:** the OCI Compose file maps `host.docker.internal` to Docker's `host-gateway` address (`172.17.0.1` on this VPS). Nginx listens on `172.17.0.1:2000` and forwards to `127.0.0.1:2000`. This keeps the bridge reachable through the Docker host gateway without exposing Hermes publicly. Configure this Nginx site once on OCI; deployments leave the host Nginx configuration untouched:

```sh
sudo install -d -m 0755 /etc/nginx/sites-available /etc/nginx/sites-enabled
sudo tee /etc/nginx/sites-available/family-assistant-hermes-bridge.conf >/dev/null <<'NGINX'
# oci-arm64 only
server {
    listen 172.17.0.1:2000;
    server_name _;
    # AI scheduled-message generator (Hermes API server); see the generator setup.
    location /p/scheduled-messages/ {
        proxy_http_version 1.1;
        proxy_set_header Host 127.0.0.1:8643;
        proxy_pass http://127.0.0.1:8643;
        proxy_read_timeout 45s;
    }
    location / {
        proxy_http_version 1.1;
        proxy_set_header Host 127.0.0.1:2000;
        proxy_pass http://127.0.0.1:2000;
    }
}
NGINX
sudo ln -sfn /etc/nginx/sites-available/family-assistant-hermes-bridge.conf /etc/nginx/sites-enabled/family-assistant-hermes-bridge.conf
sudo nginx -t && sudo systemctl reload nginx
```

On `oci-arm64`, allow only the Family Assistant Docker subnet through UFW:

```sh
sudo ufw allow from 172.19.0.0/16 to 172.17.0.1 port 2000 proto tcp comment 'Family Assistant Hermes bridge'
```

On `oci-arm64`, do not open port `2000` to public interfaces. The bridge requires authentication; verify delivery through the relay rather than relying on an unauthenticated bridge health request.

**4. Start the backend before activating the identity plugin:**

```sh
cd /opt/apps/family-assistant
docker compose pull backend
docker compose up -d backend
curl -f http://127.0.0.1:8086/healthcheck  # vps-amd64 port; use 8080 on oci-arm64
```

Check container logs if startup or migrations fail. A fresh database uses the migrations shipped in the image. Hermes is not started yet, so reminder delivery is tested only after step 8.

**5. Identity plugin.** Install the standalone identity plugin without modifying Hermes source. Copy `plugin.py`, `plugin.yaml`, and `__init__.py` from [`integrations/hermes/family_assistant_identity/`](integrations/hermes/family_assistant_identity/) to `/root/.hermes/plugins/family-assistant-identity/` on the VPS.

Run these commands on the **deployment workstation**, from the repository root:

```sh
ssh root@<server> 'mkdir -p /root/.hermes/plugins/family-assistant-identity'
scp integrations/hermes/family_assistant_identity/plugin.py \
  integrations/hermes/family_assistant_identity/plugin.yaml \
  integrations/hermes/family_assistant_identity/__init__.py \
  root@<server>:/root/.hermes/plugins/family-assistant-identity/
```

The plugin must be updated whenever its signed envelope changes; updating the backend image or Hermes does not copy it. In `/root/.hermes/.env`, set:

```dotenv
WHATSAPP_ENABLED=true
WHATSAPP_MODE=bot
WHATSAPP_ALLOWED_USERS=<comma-separated allowed phone numbers>
MCP_FAMILY_ASSISTANT_API_KEY=<same value as MCP_SERVER_KEY>
FAMILY_ASSISTANT_IDENTITY_SECRET=<same value as MCP_IDENTITY_SECRET>
```

**6. Hermes configuration.** Merge these blocks into `/root/.hermes/config.yaml` (do not replace the rest of Hermes' configuration). Substitute the actual group JID and admin number; use the bridge logs to discover the group JID. `group_allow_from` limits groups, `WHATSAPP_ALLOWED_USERS` limits senders (including group members), and the admin lists limit privileged WhatsApp commands. Add a new user's number to the sender allowlist before expecting onboarding replies:

```yaml
timezone: Asia/Jakarta

mcp_servers:
  family_assistant:
    url: http://127.0.0.1:8087/mcp  # vps-amd64 port; use 1000 on oci-arm64
    connect_timeout: 15.0
    headers:
      Authorization: Bearer ${MCP_FAMILY_ASSISTANT_API_KEY}
      X-Hermes-Channel: whatsapp
    identity_header:
      name: X-Hermes-Profile
      value_from: profile
    enabled: true

platform_toolsets:
  whatsapp: [web, browser, mcp-family_assistant]

platforms:
  whatsapp:
    extra:
      bridge_port: 3010  # vps-amd64 bridge port; use 2000 on oci-arm64
      allow_admin_from: ['<admin-number>@s.whatsapp.net', '<admin-number>']
      group_allow_admin_from: ['<admin-number>@s.whatsapp.net', '<admin-number>']
      user_allowed_commands: []
      group_user_allowed_commands: []

whatsapp:
  group_policy: allowlist
  group_allow_from: <group-jid>@g.us
  require_mention: true

plugins:
  enabled: [family-assistant-identity]
  entries:
    family-assistant-identity:
      allow_tool_override: true

display:
  platforms:
    whatsapp:
      tool_progress: false
      show_reasoning: false
      interim_assistant_messages: false
```

The plugin manifest requests `tools.override`; Hermes must grant it. Check gateway logs for `capability=tools.override decision=allow` after restart.

Append these durable rules to `/root/.hermes/SOUL.md` so new sessions follow the same onboarding flow:

```text
Reply in Indonesian for Family Assistant. At the start of a new WhatsApp
session, call account_link before registration or protected operations.
If the number has no matching account, offer registration on greetings.
Ask naturally for name and birth date, normalize the date to YYYY-MM-DD,
explain the age check, summarize the data, and call account_register only
after explicit consent. Do not ask for a one-time code when account_link
succeeds; identity_link is only for a different-number migration.
Never claim a tool action succeeded if it failed.
In a group, if a tool says the space is required, ask which Space to use and
suggest an owner/admin bind the group with space_channel_bind. If a tool
returns dm_required, ask the user to continue in a private chat. If
account_register returns phone_already_registered, tell the user to contact
the admin; do not suggest identity_link. If a protected tool returns authentication required for a
group member, call account_link for the current sender.
Use Family Assistant MCP for data; backend scheduler delivers reminders.
Do not create Hermes cron jobs for Family Assistant reminders.
Distinguish event time from database created_at/updated_at and processing time.
Never reuse a previous record's timestamp for a new event. Use the current
live-time context for today's date, not the session-start date.
If activity_create or activity_create_with_reminder allows occurred_at to be
omitted, omit it for "now" or no stated time: the backend uses the signed
WhatsApp message timestamp. If the user specifies a time, send that explicit
RFC3339 event time with its timezone; ask when the date/time is ambiguous.
For relative reminders, use after_minutes so the backend calculates the
schedule from the event time. Report occurred_at from the tool response,
not created_at/updated_at. Do not change event time without a user request.
Resolve today/yesterday and time-only event dates from the original message
time in the configured timezone; an explicit user date takes priority.
```

Keep the existing identity and personality text in `SOUL.md`; append these rules instead of replacing the file. If creating it for the first time, include the Family Assistant identity and these rules. The admin profile is cloned after this step, so it starts with the same rules.

Enable current-time context without modifying Hermes source:

```sh
hermes config set timezone Asia/Jakarta
hermes plugins install live-time --enable
```

Preserve other enabled plugins when merging `plugins.enabled`; the `live-time` installer enables its own entry. Configure the admin profile only after it is created in step 7. Do not restart or start the gateway yet.

Time handling:

- `live-time` is a community plugin in the Hermes catalog. It refreshes the current time before each model call; it is not the event timestamp. For queued or delayed messages, the event time comes from the WhatsApp gateway event.
- The identity plugin prefers the original bridge message timestamp. When it is absent it uses gateway receipt time, never the model's completion time. It also injects that original message time before each model call.
- Resolve "today", "yesterday", and time-only event dates from the message's date in the configured timezone, not the later processing date. Explicit dates win.
- The identity plugin signs that message time in a `v2` envelope. Deploy the backend first (it accepts both `v1` and `v2`), then copy the updated identity plugin files and restart Hermes. An older backend cannot verify `v2`. Legacy `v1` calls still work with explicit event times; an omitted event time without a signed message timestamp is rejected rather than guessed.

For WhatsApp LID senders, the identity plugin verifies the phone-to-LID and LID-to-phone files in the WhatsApp session directory before signing the phone identity. The default directory is `~/.hermes/whatsapp/session`; set `FAMILY_ASSISTANT_WHATSAPP_SESSION_DIR` in the gateway environment when the WhatsApp session is elsewhere. The gateway user must be able to read the session files. Missing or inconsistent mappings are rejected; the WhatsApp chat ID is kept for delivery.

Review old `/root/.hermes/memories/MEMORY.md` and `USER.md` before copying them to another server: stale link-code or Hermes cron instructions can override the intended flow.

**7. Administrator profile.** Create and configure it before starting the gateway. Keep group chats on the shared `default` profile, with web/browser and Family Assistant MCP only. Route only the administrator's direct WhatsApp chat to `admin`. On the VPS:

```sh
hermes profile create admin --clone
mkdir -p /root/.hermes/profiles/admin/plugins/family-assistant-identity
cp /root/.hermes/plugins/family-assistant-identity/plugin.py \
   /root/.hermes/plugins/family-assistant-identity/plugin.yaml \
   /root/.hermes/plugins/family-assistant-identity/__init__.py \
   /root/.hermes/profiles/admin/plugins/family-assistant-identity/
hermes -p admin plugins enable family-assistant-identity
hermes -p admin config set timezone Asia/Jakarta
hermes -p admin plugins install live-time --enable
hermes -p admin config set terminal.backend local
```

Cloning config is not a substitute for installing standalone plugin files in the new profile. Do not copy the WhatsApp session, use `--clone-channels`, or run `hermes -p admin gateway install`. The admin profile is served by the default profile's multiplexed gateway. OAuth logins are shared through Hermes' root auth store; do not manually copy single-use refresh tokens. See [Hermes profile cloning](https://hermes-agent.nousresearch.com/docs/user-guide/profiles).

Verify `hermes -p admin config get model.provider` and `hermes -p admin config get model.default`. On a fresh setup they inherit the default model. If changing providers later, run `hermes -p admin model` too; changing the default profile does not keep the admin config in sync. Review the admin `.env` for the MCP bearer and HMAC keys, and `SOUL.md` for the same onboarding and time rules. Do not expose those values in logs.

Merge this **only into the default profile's** `/root/.hermes/config.yaml`, substituting the admin number/JID:

```yaml
group_sessions_per_user: true
gateway:
  multiplex_profiles: true
  profile_routes:
    - name: admin-whatsapp-dm
      platform: whatsapp
      chat_id: "<admin-number>@s.whatsapp.net"
      profile: admin
```

> [!IMPORTANT]
> Keep `group_sessions_per_user: true`. In a shared group session Hermes steers, queues, and batches other members' messages into the running turn without the identity hook running for them. A tool call one member asked for could then be signed as another member and run with that member's permissions. The identity plugin refuses to sign tool calls in shared multi-user sessions (fail closed; the backend then returns `authentication required`), so a shared configuration makes Family Assistant tools unusable in groups. Responses stay consistent across members through the shared `SOUL.md` rules.

In `/root/.hermes/profiles/admin/config.yaml`, merge the admin WhatsApp toolsets. This matches the capabilities enabled on the current VPS; optional tool providers still need their own setup:

```yaml
platform_toolsets:
  whatsapp:
    - a2a
    - browser
    - clarify
    - code_execution
    - computer_use
    - connections
    - context_engine
    - cronjob
    - delegation
    - file
    - homeassistant
    - image_gen
    - kanban
    - mcp-family_assistant
    - memory
    - session_search
    - skills
    - spotify
    - stt
    - terminal
    - todo
    - tts
    - video
    - video_gen
    - vision
    - web
    - x_search
    - yuanbao
```

A group, including the admin's group messages, stays on `default`. Never add a group route to `admin`. Sender allowlists still apply to group members.

> [!CAUTION]
> `terminal.backend: local` executes on the host. When Hermes runs as `root`, admin DM terminal access is **root access to the VPS**, not Docker isolation.

**8. Start the gateway and verify the complete flow:**

```sh
curl -f http://127.0.0.1:8086/healthcheck  # vps-amd64 port; use 8080 on oci-arm64
hermes gateway install
hermes gateway restart
hermes gateway status
hermes status
hermes plugins list --plain --no-bundled
hermes -p admin plugins list --plain --no-bundled
hermes plugins doctor /root/.hermes/plugins/family-assistant-identity
hermes plugins doctor /root/.hermes/plugins/live-time
hermes mcp test family_assistant
```

The MCP test must list `account_link`. Then send `tautkan akun saya` from a WhatsApp number stored in `users.phone` with `phone_verified_at` set: the tool should return `status=existing`. A number whose phone is not verified must not link this way; the admin must verify it first. Send a reminder from a permitted chat and verify it is delivered there after the due time. A successful `tools/list` alone does not prove that signed WhatsApp identity works. If the agent still sees an old tool list, use `/new` in that WhatsApp chat. If a fresh session returns `authentication required`, compare the deployed plugin files with this repository and check both shared-secret pairs and the capability grant.

Verify both profiles appear in `hermes status`; the private plugins must be enabled and the WhatsApp bridge connected. Then test from WhatsApp:

- An allowlisted unregistered sender says `halo`: offer onboarding, accept a natural birth date, and register only after consent.
- An existing sender links through `account_link` without a web login or externally generated link code.
- Send an activity without a time: its `occurred_at` matches the original message time, not completion time or another record's `updated_at`.
- Send an explicit earlier time: it is preserved; an ambiguous date prompts a question. Add a relative reminder and verify it is calculated from the event time and delivered to the originating DM or group.
- Each group member has their own session in the group, and tool calls are attributed to the sender. Terminal, file, and code-execution tools are unavailable there, including to the admin. Only the admin DM targets `admin`. A sender outside the allowlist receives no bot reply.
- WhatsApp replies show neither reasoning nor tool-progress messages. `/reasoning` reports the intended effort in the admin DM.

A fresh install has no old conversation to reset. After changing toolsets on an existing installation, `/new` reloads the session's schema but starts a new conversation; use it deliberately, not as a daily time fix. Refreshing time is handled by `live-time` and the signed message context.

For later releases, follow [Updating an existing VPS](#updating-an-existing-vps).

</details>

### Updating an existing VPS

The backend image and the Hermes plugins are separate deployment artifacts. Updating the image does **not** update the plugins.

<details>
<summary>Five steps: deploy the backend, copy plugin files, update the admin profile, restart the gateway, verify on WhatsApp</summary>

When plugin files change, complete every step below using the same release checkout as the backend.

1. **VPS: deploy the backend first.** If CI already deployed it, verify the health check instead of deploying again. This order lets the backend accept the new signed identity envelope before the plugin starts sending it.

   ```sh
   cd /opt/apps/family-assistant
   docker compose pull backend
   docker compose up -d backend
   curl -f http://127.0.0.1:8086/healthcheck  # vps-amd64 port; use 8080 on oci-arm64
   ```

2. **Deployment workstation: update the plugin files.** Run from the repository root; replace `<server>` with the VPS address. Copy only these files, not the repository, `.env`, or WhatsApp sessions.

   ```sh
   ssh root@<server> 'mkdir -p /root/.hermes/plugins/family-assistant-identity'
   scp integrations/hermes/family_assistant_identity/plugin.py \
     integrations/hermes/family_assistant_identity/plugin.yaml \
     integrations/hermes/family_assistant_identity/__init__.py \
     root@<server>:/root/.hermes/plugins/family-assistant-identity/
   ```

3. **VPS: update the admin profile too.** Do not clone the profile again; preserve its configuration, credentials, and existing conversations.

   ```sh
   mkdir -p /root/.hermes/profiles/admin/plugins/family-assistant-identity
   cp /root/.hermes/plugins/family-assistant-identity/plugin.py \
     /root/.hermes/plugins/family-assistant-identity/plugin.yaml \
     /root/.hermes/plugins/family-assistant-identity/__init__.py \
     /root/.hermes/profiles/admin/plugins/family-assistant-identity/
   hermes plugins doctor /root/.hermes/plugins/family-assistant-identity
   hermes -p admin plugins doctor /root/.hermes/profiles/admin/plugins/family-assistant-identity
   hermes plugins list --plain --no-bundled
   hermes -p admin plugins list --plain --no-bundled
   ```

   Confirm `family-assistant-identity` stays enabled with its `allow_tool_override: true` grant in both profiles. Changes to default-profile `SOUL.md` or model settings do not update the admin clone; apply those separately when the release changes them.

4. **VPS: restart the single gateway and check MCP.**

   ```sh
   hermes gateway restart
   hermes gateway status
   hermes status
   hermes mcp test family_assistant
   hermes -p admin mcp test family_assistant
   ```

   If the gateway runs manually with `hermes gateway run`, stop that process in its owning terminal and run it again instead. Do not start a second gateway or a separate admin gateway.

5. **WhatsApp: verify actual behavior in a group and the admin DM.** Test linking and an activity without an explicit time; confirm `occurred_at` matches the original message time. Test a relative reminder and confirm delivery to the originating chat. A successful MCP connection alone does not prove the updated timestamp plugin is running. Use `/new` only if a changed tool catalog needs a fresh conversation; it resets chat history and is not a substitute for updating the plugin or restarting the gateway.

</details>

### Existing-database steps

Fresh installs get everything from the migrations. A database created before these changes needs the steps below.

<details>
<summary>Finance tables (migration 000013): backup, check, dirty state, and safe rollback</summary>

Migration 000013 adds new finance tables, permissions, and a menu item only. Existing tables are not altered, and the locks it takes on `spaces` and `space_members` last milliseconds.

1. Back up the database first.
2. Deploy the backend. With `RUN_MIGRATION=true` the migration applies at start. Check with `SELECT version, dirty FROM schema_migrations;` (expect version 13, not dirty). If the backend starts without the finance tables, it logs a warning and leaves the finance tools and the recurring scheduler off.
3. A dirty state (version 13, dirty) means the migration failed part-way. Confirm the DDL rolled back (no `finance_*` tables), then run `migrate force 12` and deploy again.

> [!WARNING]
> Rollback: do NOT redeploy an older image with `RUN_MIGRATION=true` after 000013 ran. golang-migrate cannot find version 13 in the older image and the service crash-loops. Either set `RUN_MIGRATION=false` for the rollback image (the finance tables stay and are ignored), or run the 000013 down migration first. The down migration DROPS ALL FINANCE DATA, so back up before running it.

</details>

<details>
<summary>Phone verification and shared-chat privacy: plugin update, per-user group sessions, group binding, backfill</summary>

This change adds no migrations, changes the plugin files, and requires a per-user group session configuration:

1. Back up the database first.
2. Deploy the backend. Migrations are unchanged; with `RUN_MIGRATION=true` nothing new applies. Check with `SELECT version, dirty FROM schema_migrations;` (the version must match the newest file in `migrations/`, currently 13, and not be dirty).
3. Set `group_sessions_per_user: true` in the default profile's `config.yaml`, re-copy the plugin files to both the default and admin profiles (steps 2 and 3 of [Updating an existing VPS](#updating-an-existing-vps)), and restart the gateway.
4. As a Space owner/admin, bind each family group from inside that group with `space_channel_bind`, naming the Space. Until then, tools that need a Space fail in that group and the assistant asks which Space to use.
5. Send `/new` in each group so old shared-session history, which may contain private data, is not carried over.
6. Run the one-time backfill SQL from [Accounts and identity linking](#accounts-and-identity-linking) (once, on the existing deployment), then find accounts that will not be able to use `account_link`:

   ```sql
   SELECT id, name, created_at FROM users
   WHERE phone IS NOT NULL AND phone <> ''
     AND phone_verified_at IS NULL AND deleted_at IS NULL;
   ```

   Expect no rows when every account came from WhatsApp. Any row is an account whose phone was not proven over WhatsApp (for example created through the API or seed). The admin should confirm ownership before manually setting `phone_verified_at`.

7. Recommended: there is no web registration UI, so disable public registration at runtime (no restart needed):

   ```sql
   UPDATE app_configs
   SET value = 'false', is_active = TRUE, updated_at = NOW()
   WHERE config_key = 'auth.public_registration_enabled' AND deleted_at IS NULL;
   ```

   Keep the HTTP API bound to localhost (do not expose port 8086 on `vps-amd64` or 8080 on `oci-arm64` publicly).

Rollback is a normal image rollback; backfilled `phone_verified_at` values are harmless to older code.

</details>

<details>
<summary>Reminder replace key: manual column and index SQL</summary>

There is no migration file for this. Fresh installs get the column and index from migration 000009. An existing database must run this idempotent SQL manually before deploying, because the code always writes the column:

```sql
ALTER TABLE reminders ADD COLUMN IF NOT EXISTS replace_key VARCHAR(128);
CREATE UNIQUE INDEX IF NOT EXISTS ux_reminders_pending_replace_key
    ON reminders (space_id, replace_key)
    WHERE status = 'PENDING' AND deleted_at IS NULL AND replace_key IS NOT NULL;
```

Before deploying, run `\d reminders` and confirm both the `replace_key` column and the `ux_reminders_pending_replace_key` index exist.

Rollback is a normal image rollback; older code ignores the nullable column, so the column and index can stay.

</details>

## Finance

Finance tracks household money inside a Space whose `category` is `finance`. Any other Space (family, personal) answers every finance tool with "not found", the same as for a non-member. Finance is reachable through MCP tools only; there are no HTTP routes. Migration `000013_create_finance_tables` adds the schema and the `finance` permissions.

- **Currency:** IDR only. Amounts are rupiah with up to two decimals, stored as an `int64` count of sen (1/100 rupiah): `1005422.44` is stored as `100542244`. Nothing is ever rounded (a third decimal is rejected) and no floats are used: amounts are parsed from text and printed with integer arithmetic. The maximum is Rp10.000.000.000 (`10000000000.00`) per transaction. The database bound `1_000_000_000_000` from migration 000013 means sen, so no further migration is needed.
- **Inputs:** an amount is a decimal string (preferred, always exact) or a number: `25000`, `"1005422.44"`. Use `.` as the decimal separator, with no thousands separators, no exponent, and no `+`. Only a credit card opening balance may be negative.
- **Outputs:** balances, summaries, budgets, and transactions are exact decimal strings: whole amounts without decimals (`"25000"`), others with two (`"1005422.44"`, `"0.50"`, negative `"-12.34"`). A JSON number with more than 15 significant digits may be shortened by the MCP SDK, which decodes numbers as floats; strings are always exact. Percentages such as `percent_used` are integers: the floor of spent * 100 / budget.
- **Balances and reports** are computed in SQL from the rows; nothing is stored. Account balance is the opening balance plus income and incoming transfers, minus expense and outgoing transfers. Credit card balances can be negative and count in the total.
- **Periods:** months and weeks are calendar periods in `Asia/Jakarta` (WIB, UTC+7). A transaction at 23:30 WIB on 30 November belongs to November even though it is already December in UTC. Weeks start on Monday.
- **Deletion:** accounts, categories, transactions, budgets, and recurring templates are soft-deleted. An account or category that has transactions can only be archived; past balances and reports do not change. Every write records an audit event.
- **Receipts, photos, and voice notes** are read by the bot only. The bot extracts the amount, merchant, and date and calls the tools; Finance stores no file or image.

<details>
<summary>Tables</summary>

### Tables

| Table | Purpose |
| --- | --- |
| `finance_accounts` | Cash, bank, e-wallet, savings, or credit card accounts with an opening balance. Names are unique per Space, case-insensitive. |
| `finance_categories` | Income and expense categories. Defaults (for example Makan, Transport, Gaji, Bonus, Lainnya) are created on the first list. The same name may exist once per kind. |
| `finance_transactions` | Income, expense, and transfer rows. A transfer has a destination account and no category. |
| `finance_budgets` | One expense budget per category per WIB month. |
| `finance_recurring` | Recurring templates (daily, weekly, monthly) that the scheduler turns into transactions. |

Every referenced account or category must belong to the same Space: composite foreign keys `(space_id, id)` enforce it in the database, and the services check it first. A recurring occurrence is unique by `(recurring_id, occurred_at)`, so it can never be posted twice.

</details>

### Finance permissions

Resource `finance`, actions `list`, `create`, `update`, `delete`, `manage`.

| Role | list | create | update | delete | manage |
| --- | --- | --- | --- | --- | --- |
| Space owner / admin | yes | yes | yes | yes | yes |
| Space member | yes | yes | own transactions only | no | no |
| Space viewer | yes | no | no | no | no |

`manage` covers accounts, categories, budgets, and recurring templates. Members create and list transactions and edit only the ones they created.

### Finance MCP tools

All tools take `space` (UUID or name), like the activity tools. In a private chat a blank `space` selects the Personal Space, which is never a finance Space, so name the finance Space explicitly there.

| Group | Tools |
| --- | --- |
| Accounts | `finance_account_create`, `finance_account_list`, `finance_account_update` |
| Categories | `finance_category_create`, `finance_category_list`, `finance_category_update` |
| Transactions | `finance_transaction_create`, `finance_transaction_list`, `finance_transaction_update`, `finance_transaction_delete` |
| Budgets | `finance_budget_set`, `finance_budget_list`, `finance_budget_delete` |
| Reports | `finance_balances`, `finance_summary` |
| Recurring | `finance_recurring_create`, `finance_recurring_list`, `finance_recurring_update`, `finance_recurring_delete` |

- An expense in a budgeted category returns `budget_status` (budget, spent, remaining, percent used).
- Two identical creates within two minutes are both stored, and the second returns `possible_duplicate` as a warning.
- `finance_summary` accepts `today`, `week`, `month` (default), `last_month`, and `custom`. It returns income, expense, net, the previous period, totals by category (expenses only), by account (income and expense), and top merchants (expenses only). `from` and `to` apply to `custom` and imply it when `period` is blank; with any other period they are rejected.
- Transfers count in neither income nor expense.
- Lists default to 50 rows and cap at 100.

### Recurring scheduler

The scheduler posts due recurring transactions and runs in-process. It is on by default.

| Variable | Default |
| --- | --- |
| `FINANCE_RECURRING_ENABLED` | `true` (set `false` to turn it off) |
| `FINANCE_RECURRING_INTERVAL` | `60s` (`2m`, `60s`, or plain seconds; below one second falls back to `60s`) |

<details>
<summary>Posting guarantees, catch-up limit, and pause reasons</summary>

Posting happens inside one database transaction with row locks, so overlapping ticks or several instances never post an occurrence twice. After downtime it posts at most 12 missed occurrences per template and drops older ones. A template whose account or category was archived or removed is paused while the other templates keep posting. A paused template shows a `pause_reason` (the scheduler also writes it to the audit log):

| Reason | When |
| --- | --- |
| `space_invalid` | The Space is gone or is no longer a finance Space. |
| `member_invalid` | The member who created the template is no longer an active member. |
| `reference_invalid` | The account or category is missing, archived, or (for a category) of the wrong kind. |
| `template_invalid` | The stored template no longer passes validation. |
| `validation_failed` | The transaction built for an occurrence fails validation. |
| `insert_rejected` | The database rejected the new row (constraint or data error). |
| `schedule_invalid` | The schedule does not move forward. |
| `retry_exhausted` | 30 runs in a row failed with an unclassified error (about 30 minutes at the default interval). |

A transient failure only skips the run and is retried on the next one. A template cannot start more than 24 hours in the past.

</details>

### Limits

- A budget month must lie within 24 months before or after the current WIB month.
- A recurring template `start_at` may be at most 24 hours in the past.
- Amounts are rupiah with at most two decimals, from `0.01` up to `10000000000.00` (Rp10.000.000.000). Zero, negative, more than two decimals (never rounded), and larger values are rejected with a field error, and nothing is written.
- A transfer needs two different accounts and no category. Archived accounts and categories cannot be used for new transactions.

### Finance integration test

`internal/integration/finance_test.go` drives the real services and repositories against PostgreSQL: accounts, budgets, expense/income/transfer with exact balances and summaries, decimal rupiah (sen) end to end including the database amount bound, duplicate warning, authorization, cross-Space isolation, the composite foreign key, the WIB month boundary, recurring posting, and soft delete. It skips when `FAMILY_ASSISTANT_TEST_DATABASE_URL` is unset, applies the migrations itself, and resets the `public` schema. Use only the throwaway local test database described in [Local PostgreSQL databases](#local-postgresql-databases).

```sh
FAMILY_ASSISTANT_TEST_DATABASE_URL='postgres://<user>:<pass>@127.0.0.1:5432/family_assistant_test?sslmode=disable' \
  go test ./internal/integration -run Finance -v
```

## Main routes

Resource routes enforce JWT authentication and the listed permission or Space membership. Public authentication and location-read routes have their own access rules. "JWT" means authenticated, with no extra permission middleware.

```text
GET /healthcheck
```

<details>
<summary>User and authentication routes</summary>

| Method | Path | Permission |
| --- | --- | --- |
| GET | `/api/user/register/status` | public |
| POST | `/api/user/register` | public, rate-limited |
| POST | `/api/user/register/otp/send` | public, rate-limited |
| POST | `/api/user/login` | public |
| POST | `/api/user/google/login` | public |
| POST | `/api/user/refresh-token` | public |
| POST | `/api/user/forgot-password` | public |
| POST | `/api/user/reset-password` | public |
| POST | `/api/user/logout` | JWT |
| GET | `/api/user` | JWT |
| POST | `/api/user` | `users:create` |
| PUT | `/api/user` | JWT |
| DELETE | `/api/user` | JWT |
| GET | `/api/user/:id` | `users:view` |
| PUT | `/api/user/:id` | `users:update` |
| DELETE | `/api/user/:id` | `users:delete` |
| PUT | `/api/user/change/password` | JWT |
| POST | `/api/user/:id/impersonate` | `users:impersonate` |
| POST | `/api/user/stop-impersonation` | JWT |
| GET | `/api/users` | `users:list` |

`POST /api/user/register` requires `birth_date` in `YYYY-MM-DD` format and enforces `MIN_INDEPENDENT_ACCOUNT_AGE`.

Session routes are registered only when Redis is available:

| Method | Path | Permission |
| --- | --- | --- |
| GET | `/api/user/sessions` | JWT |
| DELETE | `/api/user/session/:session_id` | JWT |
| POST | `/api/user/sessions/revoke-others` | JWT |

</details>

<details>
<summary>Spaces, invitations, Hermes link codes, and reminders</summary>

| Method | Path | Permission |
| --- | --- | --- |
| GET | `/api/spaces` | JWT, Space membership |
| POST | `/api/spaces` | JWT |
| GET | `/api/spaces/:space_id/members` | JWT, Space membership |
| POST | `/api/spaces/:space_id/invitations` | JWT, Space membership |
| POST | `/api/invitations/accept` | JWT |
| POST | `/api/hermes/link-codes` | JWT |
| DELETE | `/api/hermes/link` | JWT |
| POST | `/api/reminders` | JWT, Space membership |
| GET | `/api/reminders?space_id=<space-id>` | JWT, Space membership |
| POST | `/api/reminders/:reminder_id/complete?space_id=<space-id>` | JWT, Space membership |

Activity CRUD (including combined activity/reminder creation), Space update/archive, member role changes and removal, invitation list/revoke, and reminder update/delete are MCP-only. Do not assume every MCP tool has a matching HTTP route.

</details>

<details>
<summary>Roles, permissions, menus, configurations, and audits</summary>

| Method | Path | Permission |
| --- | --- | --- |
| GET | `/api/roles` | `roles:list` |
| POST | `/api/role` | `roles:create` |
| GET | `/api/role/:id` | `roles:view` |
| PUT | `/api/role/:id` | `roles:update` |
| DELETE | `/api/role/:id` | `roles:delete` |
| POST | `/api/role/:id/permissions` | `roles:assign_permissions` |
| GET | `/api/permissions` | `permissions:list` |
| GET | `/api/permissions/me` | JWT |
| POST | `/api/permission` | `permissions:create` |
| GET | `/api/permission/:id` | `permissions:view` |
| PUT | `/api/permission/:id` | `permissions:update` |
| DELETE | `/api/permission/:id` | `permissions:delete` |
| GET | `/api/menus/active` | JWT |
| GET | `/api/menus/me` | JWT |
| GET | `/api/menus` | `menus:list` |
| GET | `/api/menu/:id` | `menus:view` |
| PUT | `/api/menu/:id` | `menus:update` |
| GET | `/api/configs` | `configs:list` |
| GET | `/api/config/:id` | `configs:view` |
| PUT | `/api/config/:id` | `configs:update` |
| GET | `/api/audits` | `audits:list` |
| GET | `/api/audit/:id` | `audits:view` |

</details>

<details>
<summary>Locations and media</summary>

| Method | Path | Permission |
| --- | --- | --- |
| GET | `/api/location/province` | public |
| GET | `/api/location/city?province_code=11` | public |
| GET | `/api/location/district?city_code=1101` | public |
| GET | `/api/location/village?district_code=110101` | public |
| POST | `/api/location/sync` | `locations:sync` |
| GET | `/api/location/sync/:id` | `locations:sync` |

Location architecture:

- PostgreSQL is the source of truth for provinces, cities, districts, and villages.
- Redis is used only as a runtime cache.
- The shared Location Service is used only for sync/import into the database.
- Location sync runs asynchronously: start the job with `POST /api/location/sync` and poll its status with `GET /api/location/sync/:id`.
- Use scoped sync for regular updates. `level=all` is meant for the initial bootstrap because it does a full hierarchical import.

Media routes are registered only when `MEDIA_ENABLED=true`:

| Method | Path | Permission |
| --- | --- | --- |
| POST | `/api/media` (multipart field `file`) | JWT, rate-limited |
| DELETE | `/api/media/:id` | owner or `superadmin` |

Uploaded media metadata is stored in PostgreSQL. Object names are generated by the server. Delete accepts only a media UUID. A failed metadata insert triggers storage cleanup, and upload and delete attempts are written to the audit trail.

</details>

## Module seed helper

To avoid writing menu and permission seed SQL by hand for every new module, use the helper command:

```bash
go run ./cmd/module-seed \
  --name projects \
  --display-name "Projects" \
  --path /projects \
  --icon bi-folder \
  --order-index 905
```

<details>
<summary>What it generates and its optional flags</summary>

The command prints SQL for:

- one `menu_items` row
- matching `permissions` rows for the same resource
- optional default `role_permissions` grants

This prevents mismatch bugs such as `menu_items.name = projects` with `permissions.resource = project`.

| Optional flag | Example |
| --- | --- |
| `--parent-name` | `--parent-name education` |
| `--resource` | `--resource reports` |
| `--actions` | `--actions list,view,export` |
| `--grant-roles` | `--grant-roles admin,superadmin` |

For nested menus, `--parent-name` generates a `parent_id` subquery, so the migration stays declarative and consistent.

</details>

## How to add a new module

Keep new modules aligned with the permission-first design.

<details>
<summary>Three steps: backend layers, migration, and route permissions</summary>

### 1. Add the backend layers

Create:

- `internal/domain/<module>`
- `internal/dto`
- `internal/interfaces/<module>`
- `internal/repositories/<module>`
- `internal/services/<module>`
- `internal/handlers/http/<module>`
- route registration in `internal/router/router.go`

Route registration:

- Use the existing router helpers for shared dependencies instead of recreating the same wiring in every route group.
- Protect endpoints with `PermissionMiddleware(resource, action)`.
- Pass `r.auditService()` to handlers that write audit trails.

Handler audit trails:

- Embed `handlercommon.AuditWriter` in handlers that write audit events.
- Call `h.WriteAudit(ctx, event)` for mutation success and failure paths.

Repository implementation:

- Reuse `internal/repositories/generic.GenericRepository[T]` for `Store`, `GetByID`, `GetAll`, `Update`, and `Delete`.
- Embed `interfacegeneric.GenericRepository[T]` in module repository interfaces for the common contract.
- Configure searchable columns, allowed filters, and sortable columns through `repositorygeneric.QueryOptions`.
- Add custom methods in the module repository only when the query is business-specific.

### 2. Add migration

For a new business module, create:

- the business table(s)
- one `menu_items` row for the module
- the required `permissions` rows for the same resource name
- an optional default `role_permissions` seed

Use the same resource name across menu and permissions (for example, menu name `projects` and permission resource `projects`). This is what lets menus be derived automatically from permissions.

Tip: use `go run ./cmd/module-seed ...` to generate the menu and permission seed block before pasting it into the migration.

### 3. Protect routes with permissions

```go
mdw.PermissionMiddleware("projects", "list")
mdw.PermissionMiddleware("projects", "view")
mdw.PermissionMiddleware("projects", "create")
mdw.PermissionMiddleware("projects", "update")
mdw.PermissionMiddleware("projects", "delete")
```

Avoid role-name checks for module access unless the case is explicitly special, like `superadmin`.

</details>

## Role management flow

Recommended admin flow:

1. Create a role.
2. Assign permissions to the role.
3. Do not assign menus manually.
4. Let menu visibility be derived from permissions automatically.

Menu management:

- `menus` is code-defined, but selected presentation fields may still be updated at runtime.
- Do not create or delete menus through the admin API.
- Structural changes such as adding new menus go through code and migration.

This prevents drift between what a user can see and what a user can actually access.

## Notes

- `role_menus` still exists in the base schema for compatibility, but runtime access control does not depend on it.
- For new modules, prefer permission-based design from the start.
- With nested menus, parent menu visibility is resolved automatically when the child menu is permitted.
