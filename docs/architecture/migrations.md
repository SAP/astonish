# Migration Management

## Current Ent workflow

The active store is `pkg/store/entstore`, using Ent schemas under
`ent/{platform,org,team,personal}/schema`. Generate clients and migration
metadata with `make ent-generate`; do not hand-edit generated clients.
The scoped router reconciles schemas when provisioning or opening a database.
PostgreSQL open paths preserve existing columns and extra indexes by skipping
ModifyColumn, DropIndex and DropColumn. SQLite reconciliation retains existing
rows and applies additive schema changes.

Sessions carry `purpose` (`chat` | `bot`, default `chat`) and `retention`
(`standard`). Scheduled jobs use the `bot_routine` mode (payload fields
`bot_id`, `bot_scope`, `bot_routine_id`) for Bot routines; other scheduler modes
are unchanged.

Verification:

```sh
make ent-generate
go test ./pkg/store/... ./pkg/memory/... -count=1
```

Sessions (personal and team) also carry the optional JSON column
`mode_model_pins` (per-mode Plan/Factory model pins; Normal stays in
`provider_name` / `model_name`). It is additive and needs no data migration.

## Agent-team Bot tables

The engine-based Bots add three additive tables to the personal and team scopes: `agent_bots`, `agent_runs` and `agent_packs` (see `agent-teams.md`). They are created by Ent's automatic schema update and need no data migration. The table names differ from the legacy `bots`/`bot_*` tables, so old rows are never read as new Bots.

## Versioned upgrade steps

Ent's `Schema.Create` is additive: it never removes structure an older release
left behind. When a release must remove or reshape such structure before
`Schema.Create` can succeed, it registers an **upgrade step** in
`pkg/store/entstore/upgrades.go` instead of shipping a manual script.

- **Ledger.** Every team and personal scope database (a SQLite file, or a
  `team_*` / `personal_*` PostgreSQL schema) has `astonish_schema_upgrades`
  (`id`, `version`, `applied_at`): one row per applied step and the row
  `@opened` with the version that last opened the database. A database without
  the ledger was last opened by `upgradeLedgerBaseline` (v3.9.7) or older.
  Backups skip the ledger.
- **When a step runs.** Before every `Schema.Create` (open and provisioning
  paths), `runUpgrades` applies each step of that scope that is not in the
  ledger yet and whose `UpTo` is >= the version that last opened the database.
  A non-release build (`dev`) always qualifies; steps detect their own
  preconditions, so on a fresh or already-clean database they are no-ops that
  are just recorded. The steps and the ledger update share one transaction; on
  PostgreSQL it holds an advisory lock per schema, so API pods and workers
  starting together apply a step exactly once.
- **Failure.** A failing step aborts the open with `schema upgrade <id> for
  <database> (database last opened by <version>)`; nothing is changed.
- **Adding a step.** Append an `upgradeStep{ID, UpTo, Scopes, Apply}` with a
  stable, dated ID; `UpTo` is the last release whose databases contain the
  structure. `Apply` gets the transaction and the dialect and must work on both
  SQLite and PostgreSQL (helpers: `upgradeTableExists`, `upgradeColumnExists`,
  `upgradeChildRefs`). Test it on a database built like the old release
  (`upgrades_test.go`) and on PostgreSQL with `ASTONISH_TEST_UPGRADE_PG_DSN`.
  List it below.

| Step | Up to | Scopes | What it does |
|---|---|---|---|
| `2026-12-remove-legacy-bots` | v3.9.7 | team, personal | Removes the never-released legacy Bot structure that v3.9.x created behind `bots_ui`: the `bots` / `bot_*` tables, legacy Bot sessions (`bot_home` / `bot_run`, retention `bot`) with their referencing rows, `bot_trigger` jobs, and the columns `sessions.bot_id` / `bot_run_id`, `sandbox_sessions.bot_home_binding`, `personal_settings.bot_email`. The legacy `bot_owner_id` index otherwise collides with the new `agent_bots` index. Never touches `agent_*`. |
| `2026-12-remove-fleet` | v3.11.0 | team, personal | Removes the deleted Fleet subsystem: the tables `fleet_mailbox_messages`, `fleet_monitor_state`, `fleet_plans`, `fleet_run_states`, `fleet_setup_drafts`, `fleet_setup_profiles`, `fleet_tasks`, `fleet_templates`; Fleet sessions (non-empty `sessions.fleet_key`) and their sub-agent descendants (`parent_id`, not a foreign key) with every row that references them; `fleet_poll` scheduled jobs; and the `session_fleet_key` index plus the columns `sessions.fleet_key` / `fleet_name`. Only the listed tables are dropped (`fleetTableNames`). |
| `2027-01-remove-drills` | v3.11.0 | team, personal | Removes the discontinued Drill module (remove-drills): drops the `drill_reports` table (the team `DrillReport` entity) and deletes saved drills and drill suites, the `flows` rows with `type IN ('drill','drill_suite')`. Regular flows are kept. |

During a rolling upgrade from v3.9.7, the old pods still serving traffic read
`sessions.bot_id` / `bot_run_id` after the new pods dropped them, so their
session requests fail until they are replaced. This short window is accepted;
use `strategy: Recreate` or scale to 0 first to avoid it.

Personal file-store sessions (`~/.config/astonish/sessions/index.json` and
its jsonl transcripts) are not a database, so the Fleet step does not reach
them. `session.NewFileStore` removes them instead, once per directory
(marker `.fleet-sessions-removed`): index entries with a `fleetKey`, their
sub-agent descendants, their transcripts and their thread-index entries.
Sandbox containers of deleted Fleet sessions are not destroyed by either
step; the regular orphan prune removes any registered container whose session
no longer exists, and the k8s GC reaps `astonish.io/type=fleet` pods.

The legacy Bot step deletes data that cannot be restored by the application (legacy Bot
tables, legacy Bot sessions with their events, `bot_trigger` jobs). The feature
was never released, but back up the databases before upgrading a deployment
that enabled `bots_ui`. Only tables in the step's explicit list
(`legacyBotTableNames`) are dropped; any other `bot_*` table is left alone.

The Fleet step deletes data that cannot be restored by the application (Fleet
templates, plans, setup profiles and drafts, run state, mailboxes, task boards,
Fleet sessions with their events, `fleet_poll` jobs). Back up the databases
before upgrading from v3.11.0 or older. During a rolling upgrade, old pods still
read `sessions.fleet_key` / `fleet_name` after the new pods dropped them, so
their session requests fail until they are replaced; use `strategy: Recreate`
or scale to 0 first to avoid it.

`UpTo` is `v3.11.0`: the step runs on any database last opened by v3.11.0 or
earlier. A v3.11.x patch release cut from a branch that still contains drills
would record a newer opener version and skip the step; if such a release is
ever cut, raise `UpTo` to that patch version in the release that removes drills.

The remove-drills step deletes data that cannot be restored by the application
(drill reports, saved drills and drill suites). Drills were discontinued
without an export; back up the databases before upgrading from v3.11.0 or
older if you need to keep them. Old pods still serving traffic during a
rolling upgrade fail drill requests after the new pods dropped
`drill_reports`; other requests are unaffected.

`@opened` always records the version of the binary that opened the database
last, also on a downgrade. A step's gate therefore uses the most recent
opener: after a newer binary opened a database, an older ledger-aware binary
overwrites `@opened` with its own version, and steps already in the ledger are
never re-applied. Steps must stay idempotent so this ordering is harmless.

## Historical Atlas workflow (not the active Ent implementation)

The remainder documents the former sqlitestore/pgstore workflow. Its paths and
commands are historical reference, not instructions for current schema changes.

Astonish uses [Atlas](https://atlasgo.io/) as a dev-time schema diff tool to generate SQL migration files. At runtime, the existing `migrate()` functions in sqlitestore/pgstore apply migrations unchanged — Atlas is never imported into the binary.

## Architecture

```
schema/                         ← Desired state (source of truth)
├── platform/
│   ├── schema.pg.sql
│   └── schema.sqlite.sql
├── org/
│   ├── schema.pg.sql
│   └── schema.sqlite.sql
├── team/
│   ├── schema.pg.sql
│   └── schema.sqlite.sql
└── personal/
    ├── schema.pg.sql
    └── schema.sqlite.sql

atlas.hcl                       ← Atlas project config (8 environments)

pkg/store/pgstore/migrations/   ← Generated migration files (committed)
pkg/store/sqlitestore/migrations/
```

## Workflow: Adding a Schema Change

1. **Edit the schema file** (single source of truth):
   ```bash
   # e.g., add a new table to team scope (both dialects)
   vim schema/team/schema.pg.sql
   vim schema/team/schema.sqlite.sql
   ```

2. **Generate the migration** (Atlas diffs desired vs. current state):
   ```bash
   # PG migrations (primary use case — Atlas handles these cleanly)
   make migrate-diff ENV=team_pg NAME=add_notifications

   # SQLite migrations: write manually (see Limitations below)
   ```

3. **Review** the generated SQL in `pkg/store/pgstore/migrations/team/`

4. **Commit** both the schema change and the migration together.

## Environments

| Environment | Schema Source | Migration Dir | Dev URL |
|---|---|---|---|
| `platform_pg` | `schema/platform/schema.pg.sql` | `pkg/store/pgstore/migrations/platform/` | `docker://postgres/16/dev` |
| `platform_lite` | `schema/platform/schema.sqlite.sql` | `pkg/store/sqlitestore/migrations/platform/` | `sqlite://dev?mode=memory` |
| `org_pg` | `schema/org/schema.pg.sql` | `pkg/store/pgstore/migrations/org/` | `docker://postgres/16/dev` |
| `org_lite` | `schema/org/schema.sqlite.sql` | `pkg/store/sqlitestore/migrations/org/` | `sqlite://dev?mode=memory` |
| `team_pg` | `schema/team/schema.pg.sql` | `pkg/store/pgstore/migrations/team/` | `docker://postgres/16/dev` |
| `team_lite` | `schema/team/schema.sqlite.sql` | `pkg/store/sqlitestore/migrations/team/` | `sqlite://dev?mode=memory` |
| `personal_pg` | `schema/personal/schema.pg.sql` | `pkg/store/pgstore/migrations/personal/` | `docker://postgres/16/dev` |
| `personal_lite` | `schema/personal/schema.sqlite.sql` | `pkg/store/sqlitestore/migrations/personal/` | `sqlite://dev?mode=memory` |

## `{{schema}}` Placeholder Handling

Team and personal PG schemas use `{{schema}}` for multi-tenant isolation (replaced at runtime with e.g., `team_general` or `personal_abc123`). Atlas can't parse this directly, so:

- `make migrate-diff` preprocesses: `{{schema}}` → `public` (for Atlas to parse)
- After generation: `public.` → `{{schema}}.` in the output migration
- The resolved files (`schema.pg.resolved.sql`) are gitignored

## Makefile Targets

```bash
make migrate-diff ENV=<env> NAME=<name>  # Generate migration for one env
make migrate-diff-all NAME=<name>         # Generate for all 8 envs
make migrate-verify                       # Validate atlas.sum integrity
make migrate-status                       # Show migration status per env
```

## Pre-commit Hook

The hook enforces two rules:

1. If `schema/*.sql` files are staged without corresponding migration files → **blocks commit** (reminds you to run `make migrate-diff`)
2. If migration files are staged → validates `atlas.sum` integrity (no tampered or missing hash entries)

## CI (lint.yml)

The `migration-drift-check` job runs `atlas migrate validate` on all 8 directories. Fails if any `atlas.sum` is inconsistent with its migration files.

## Baselining (One-Time Setup)

After initial Atlas setup, run `scripts/atlas-baseline.sh` to generate the initial `atlas.sum` files for existing migrations. This has already been done — the sum files are committed.

## Limitations

### SQLite (Community Edition)

Atlas community edition has two limitations affecting SQLite:

1. **Triggers/FTS5 require Atlas Pro** — The `org`, `team`, and `personal` SQLite schemas use FTS5 virtual tables with content-sync triggers. Atlas community edition cannot parse these. Migrations for these scopes must be written manually.

2. **Inline UNIQUE normalization** — SQLite `UNIQUE` column constraints create implicit indexes with auto-generated names. Atlas sees these differently from explicit `CREATE UNIQUE INDEX` statements, producing cosmetic drop/recreate diffs. The `platform_lite` environment (no triggers) works but may emit cosmetic no-op index changes on initial diff.

**Recommendation**: Use Atlas primarily for **PostgreSQL migrations** (`*_pg` environments). For SQLite, write migrations manually and update the schema file + `atlas.sum` together. The schema files still serve as the canonical reference for what the database should look like.

### Updating atlas.sum for manual migrations

After writing a SQLite migration manually:
```bash
# Add your migration file, then re-hash
atlas migrate hash --env team_lite
```

## Prerequisites

- **Atlas CLI**: `curl -sSf https://atlasgo.sh | sh`
- **Docker** (for PG environments): Atlas uses `docker://postgres/16/dev` to spin up a temporary PG instance for schema diffing

## Key Design Decisions

- **Dev-time only**: Atlas never appears in the Go binary or runtime. Zero runtime risk.
- **Existing `migrate()` unchanged**: sqlitestore and pgstore continue to embed and apply SQL files via `schema_migrations` at startup.
- **Two SQL files per scope**: `.pg.sql` + `.sqlite.sql` — no HCL, familiar format.
- **`atlas.sum` committed**: Provides integrity verification without needing Atlas at runtime.
- **PG primary, SQLite manual**: Atlas diff generation works cleanly for PG; SQLite migrations are written manually due to trigger/FTS5 limitations.
