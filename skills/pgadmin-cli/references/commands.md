# pgadmin-cli command reference

This file is compiled from `pgadmin-cli help <command>`. If it differs from the installed version, the output of `pgadmin-cli help` takes precedence.

## Global parameters

All commands accept the following parameters:

| Parameter | Description |
|---|---|
| `--url URL` | pgAdmin URL. Taken from this parameter, then `$PGADMIN_URL`, then the last saved URL |
| `--insecure` | Skip TLS certificate verification (when pgAdmin uses a self-signed certificate) |
| `--no-proxy` | Do not use HTTP(S)_PROXY when accessing pgAdmin |
| `--timeout DUR` | Statement timeout, default 30s, allowed range 1s–1h |
| `-h, --help` | Show command help |

Most commands also accept:

| Parameter | Description |
|---|---|
| `-d 'Server/db'` | Target database. With only the server name, the server's maintenance database is used |
| `-f table\|json\|csv` | Output format |

SQL input methods (for `query` and `exec`); only one of the following three may be used:

1. A quoted argument: `query "select 1"`
2. A file: `--file q.sql`. `--file -` means read from stdin
3. A pipe: `cat q.sql | pgadmin-cli query`

Whichever method is used, the content must be **one** statement. A trailing semicolon and comments do not matter.

## Session

| Command | Description | Can the agent run it? |
|---|---|---|
| `auth status` | Show URL, login status, default database, write guard status | ✅ |
| `auth login [--url U] [--email E] [--password-stdin]` | Log in. Tries only once; saves only the session cookie, never the password | ❌ ask the user to run it |
| `auth set-cookie '<pga4_session>' --user-agent '<browser UA>'` | Import a browser session, for SSO/MFA logins | ❌ ask the user to run it |
| `auth logout` | Log out | Only when the user asks for it |

## Browsing (read-only)

| Command | Description |
|---|---|
| `dbs [server] [-f json]` | List the servers and databases saved in pgAdmin. JSON fields: `server`, `database`, `status`, `target`. Queried live on every run, no cache |
| `use 'Server/db'` / `use` / `use --clear` | Set, show, or clear the default database. Changes the user's configuration, so get the user's consent first |
| `tables [pattern] [-s schema] [--limit N]` | List tables, partitioned tables, views, materialized views, and foreign tables; at most 1000 by default. JSON fields: `schema`, `name`, `type`, `est_rows`, `size`, `comment`. The pattern is case-insensitive, `*` and `%` are wildcards, `sales.*` means all objects in the sales schema |
| `describe <table>` | Show columns (type, nullable, default, comment), constraints, indexes, foreign keys referencing the table, and triggers; for views also the definition. `-f json` outputs one object containing all of these sections; `-f csv` outputs only the column list |

## Queries (read-only)

```
pgadmin-cli query '<sql>' [-d Server/db] [--limit N] [-f table|json|csv] [--file F]
```

- Only one read-only statement can be executed: SELECT, WITH … SELECT, VALUES, TABLE, EXPLAIN, SHOW.
- Execution: runs inside `BEGIN READ ONLY` with statement_timeout and lock_timeout, and is always rolled back at the end.
- Statements that are rejected:
  - write statements, multiple statements
  - `FOR UPDATE`
  - data-modifying CTEs
  - EXPLAIN ANALYZE on a write statement
  - functions with side effects (pg_terminate_backend, lo_*, dblink, pg_read_file, etc.)
- `--limit N`: default 100, maximum 10000. The CLI caps top-level SELECTs to avoid returning too much data: it appends `LIMIT` to the original text, or replaces a larger `LIMIT` value in place, so line numbers and positions in server errors match the SQL as written. When the limit is exceeded:
  - table format: the last stdout line is `... truncated at N rows`
  - json/csv format: this notice is written to stderr
- Output formats:
  - table: columns aligned, NULL shown as `NULL`, newlines escaped as `\n`
  - json: array of objects, column order preserved, numeric and json types keep their original type
  - csv: follows RFC 4180, NULL output as an empty field

## Write operations

```
pgadmin-cli exec '<sql>' [-d Server/db] [--dry-run] [--max-rows N] [--preview-rows N] [-f table|json] [--file F]
```

- Executes one INSERT, UPDATE, DELETE, or allowed DDL per call.
- A preview always runs first: the statement is actually executed once inside a transaction, then rolled back.
- With `--dry-run`, only the preview is done: no plan is created, and the write guard does not need to be initialized first. But the dry run really executes the statement and then rolls it back: it takes locks, fires triggers, and consumes sequence values; when the database is locked with `lock`, dry runs are refused as well (`DB_LOCKED`).
- Without `--dry-run`:
  - In an environment without a terminal (agent): the plan is saved and the command exits with exit code 4 and `CONFIRM_REQUIRED`; a human then runs `approve`.
  - In a terminal: goes straight into the two confirmations.
- Parameters:
  - `--max-rows N`: maximum number of affected rows, default 100, maximum 10000. **Do not raise it without the user's consent.**
  - `--preview-rows N`: number of sample rows shown in the preview, default 20, range 0–1000.
- Risk levels:
  - HIGH: DDL, more than 100 affected rows, or ON DELETE CASCADE involved. Approval requires typing the table name.
  - LOW: everything else. Approval requires typing `yes`.
- Fields of the `-f json` preview output:

  | Field | Description |
  |---|---|
  | `target` | Target database |
  | `statement` | The statement to execute |
  | `class`, `kind`, `objects` | Statement class, operation type, objects involved |
  | `rows`, `max_rows` | Expected affected rows, row limit |
  | `risk` | Risk level |
  | `warnings` | Warnings |
  | `sample`, `sample_note` | Sample data and its description |
  | `plan_id`, `expires_at`, `approve_command` | Plan id, expiry time, approval command |

| Command | Description | Can the agent run it? |
|---|---|---|
| `approve <plan-id>` | Re-run the dry run → drift detection → two confirmations → commit. The risk level and confirmation word are computed from the fresh dry run, not taken from the plan file | ❌ human only |
| `plans [ls] [-f json]` | List plans awaiting approval (also cleans up expired ones) | ✅ |
| `plans show <id>` | First prints the re-analyzed statement, then the preview recorded when the plan was created (marked as unverified) | ✅ |
| `plans rm <id>` | Delete a plan | Only plans you created yourself and have confirmed are no longer needed |

A plan can be used only once and expires after 30 minutes.

## Guard (human only)

| Command | Description |
|---|---|
| `guard init` / `guard passwd` | Set or change the write passphrase. The passphrase is read only from the terminal |
| `guard status` | Show the guard status (the agent may run this) |
| `lock [Server/db]` | Freeze writes to a database, including `--dry-run` dry runs |
| `unlock [Server/db]` | Lift the freeze; requires the passphrase |

## Environment variables

| Variable | Purpose |
|---|---|
| `PGADMIN_URL` | pgAdmin URL |
| `PGADMIN_EMAIL` / `PGADMIN_PASSWORD` | Automatic re-login after the session expires. Once a set of credentials has failed, it is not tried again |
| `PGADMIN_DB` | Default target database; takes precedence over the `use` setting |
| `PGADMIN_DB_PASSWORD_<SERVER>` / `PGADMIN_DB_PASSWORD` | Used when pgAdmin asks for the database password. `<SERVER>` is the server name in upper case, with non-alphanumeric characters replaced by `_` |
| `PGADMIN_USER_AGENT` | Browser UA used by `auth set-cookie` |
| `PGADMIN_CLI_HOME` | State directory, default `~/.pgadmin-cli` |
| `PGADMIN_INSECURE=1` / `PGADMIN_NO_PROXY=1` | Same effect as the corresponding global parameters |
| `PGADMIN_CLI_DEBUG=1` | Print a summary of every HTTP request to stderr, for troubleshooting |
