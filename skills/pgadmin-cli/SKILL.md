---
name: pgadmin-cli
description: Read and change PostgreSQL data through pgAdmin 4 with the `pgadmin-cli` binary (no direct DB access needed). Use whenever the user asks (in any language) to look at databases/tables/columns, run SQL, check or count data, explain a query, or insert/update/delete/alter data in a database reachable via pgAdmin — e.g. "look something up in the database…", "show me the table structure", "run this SQL", "change these few rows", targets like 'Server/db'. Covers read-only queries, schema exploration and the human-approved write workflow.
---

# pgadmin-cli: Accessing PostgreSQL through pgAdmin

`pgadmin-cli` executes SQL through the pgAdmin 4 Query Tool API:
- Reads run inside a read-only transaction and are always rolled back at the end.
- Writes: you first generate a preview and a plan; a **human** then approves it in a terminal before it is committed.
- stdout carries data only; errors go to stderr in the format `error[CODE]: …` plus `hint: …`, with fixed exit codes.

Reference documents:
- Commands and parameters: [references/commands.md](references/commands.md)
- Error codes and how to handle them: [references/errors.md](references/errors.md)

## Hard rules (must be followed)

1. **Never try to approve a write operation.**
   - `approve`, `guard init/passwd` and `unlock` can only be run by a human in an interactive terminal, and require the write passphrase.
   - Do not emulate a terminal (script/expect/pty etc.), and do not ask for or guess the passphrase.
   - Do not read or modify the files under `~/.pgadmin-cli/`.
2. **Do not bypass the CLI to access pgAdmin directly.** Do not call the API with the session cookie using curl or similar tools. That bypasses the guard, and pgAdmin destroys the session as a result.
3. **Do not ask for the pgAdmin password or the database password in the conversation.** When a login or a database password is needed, ask the user to run the command in their own terminal.
4. **Stop immediately on `LOGIN_FAILED` or `LOGIN_SKIPPED` and hand over to the user.** Retrying causes pgAdmin to lock the account.
5. **Execute only one SQL statement per call, and do not write BEGIN/COMMIT.** Multi-step changes must be split into several `exec` calls, each of which needs human approval.
6. **Do not raise `--max-rows` without the user's explicit consent.** Also do not rewrite SQL to get around the guard, for example by adding `WHERE true` or by splitting it into several nearly identical statements.
7. **When a database is locked with `lock`, do not start write operations on it (including `--dry-run`), and do not suggest that the user `unlock` it.**
8. **`--dry-run` is not a harmless read-only operation.** A dry run really executes the statement and then rolls it back: it takes locks, fires triggers and consumes sequence values, and DDL may rewrite or scan a whole table. Get the user's consent before dry-running DDL on a production database or a large table.
9. **Never retry after `COMMIT_UNKNOWN` (exit code 7).** The change may already have been applied. First verify the data with `query`, tell the user the result, and let the user decide the next step.

## Standard workflow

### 0. Check the login status

```bash
pgadmin-cli auth status
```

- Exit code 0 and `logged in: yes` is shown: continue with the next step.
- Exit code 2: ask the user to run `pgadmin-cli auth login --url <pgAdmin URL> --email <email>` in a terminal. For SSO logins use `auth set-cookie` instead; see commands.md.
- `write guard: not initialized` is shown: read-only operations are not affected. When a write is needed, ask the user to run `pgadmin-cli guard init` at that point.

### 1. Determine the target database

```bash
pgadmin-cli dbs -f json      # [{"server":..,"database":..,"status":..,"target":"Server/db"}]
```

- Use `-d '<target>'` on all subsequent commands to select the database. If `auth status` shows a `default db`, `-d` can be omitted.
- When `target` is null and the status is `server not connected`: ask the user to run `pgadmin-cli dbs '<server name>'` once in a terminal and enter the database password. After that it does not need to be entered again for the rest of this login session.
- **When the database name is ambiguous** (for example both prod and staging exist), ask the user first; do not guess.

### 2. Learn the table structure (mandatory before writing SQL)

```bash
pgadmin-cli tables -d 'S/db' '%order%' -f json            # fuzzy match by name; 'sales.*' also works
pgadmin-cli describe -d 'S/db' sales.t_order -f json      # columns, constraints, indexes, foreign keys, triggers
```

- Do not guess column names. Mixed-case table names must be double-quoted, for example `'"MyTable"'`.
- Look at `est_rows` first to understand the table size. When querying large tables, include filter conditions and use indexed columns where possible.

### 3. Read-only queries

```bash
pgadmin-cli query -d 'S/db' -f json --limit 200 "select id, status from sales.t_order where created_at >= now() - interval '1 day'"
pgadmin-cli query -d 'S/db' -f json --file ./report.sql          # read SQL from a file; the file may contain only one statement
cat q.sql | pgadmin-cli query -d 'S/db' -f csv                   # read SQL from stdin
```

- Allowed statements: SELECT, WITH … SELECT, VALUES, TABLE, EXPLAIN, SHOW. EXPLAIN ANALYZE may only be used on read-only statements.
- When only statistics are needed, use `count(*)` or `group by` directly; do not pull the whole table back.
- `--limit` defaults to 100 rows, at most 10000 rows. When the result is truncated:
  - json/csv format: the truncation notice `... truncated at N rows` is written to stderr.
  - table format: the truncation notice is the last line of stdout.
  - After truncation, tell the user the result is incomplete, or switch to an aggregate query or a paginated query (`order by id` plus `where id > <max of the previous batch>`).
- On a timeout (`QUERY_TIMEOUT`), first add filter conditions or optimize the SQL. Only if really necessary, relax it with `--timeout 2m` (1s to 1h allowed); do not raise it from the start.
- Performance analysis: `query "explain (analyze, buffers) select …"`.

### 4. Write operations (INSERT / UPDATE / DELETE / DDL)

```bash
# optional: only look at the effect, without creating a plan
pgadmin-cli exec -d 'S/db' --dry-run "update sales.t_order set status = 7 where id in (10, 11)"
# create a plan awaiting human approval
pgadmin-cli exec -d 'S/db' "update sales.t_order set status = 7 where id in (10, 11)"
```

**Ending with exit code 4 and `error[CONFIRM_REQUIRED]` is the normal result, not a failure.** At this point the preview has already been printed to stdout, including:
- the `plan:` line: plan id and expiry time
- target database, number of affected rows, risk level (LOW or HIGH)
- warnings: triggers that will fire, `ON DELETE CASCADE` foreign keys, dependent views, etc.
- sample data: UPDATE lists the before/after values per primary key; DELETE lists the rows that will be deleted; INSERT lists the rows that will be inserted

If programmatic parsing is needed, add `-f json`. Available fields: `plan_id`, `approve_command`, `expires_at`, `rows`, `risk`, `warnings`, `sample`, `sample_note`.

**After getting the preview, reply to the user using the template below (in the user's language), then stop and wait for the user to act:**

```text
I have created a write plan (NOT executed yet); you need to approve it in your terminal:

Database: <target>
Statement: <SQL>
Affected rows: <rows>   Risk: <risk>
Warnings: <warnings; write "none" if there are none>
<paste the changes / sample table from the preview verbatim>

If everything is correct, run in your terminal:
    pgadmin-cli approve <plan_id>
(Confirmation 1: type yes, or the table name when the risk is HIGH — if the table name has quotes, type them too; confirmation 2: type the write passphrase; the plan is valid for 30 minutes)
```

After the user says it has been approved:
- Use `query` to verify the data matches expectations, and tell the user the result.
- If the user reports `PLAN_DRIFT` or `PLAN_EXPIRED` from approve, the data has changed or the plan has expired. Run `exec` again to generate a new preview, then ask the user to approve again.
- If the user reports `PLAN_INVALID`, the plan file content was abnormal and has been discarded. Run `exec` again.
- If the user reports `COMMIT_UNKNOWN`: **do not run `exec` again.** First use `query` to verify whether the change has taken effect, then tell the user.

Rules enforced by the CLI:
- UPDATE and DELETE must have a WHERE clause, and it must not be a constant expression (such as `WHERE true`, `WHERE 1=1`). The CLI cannot recognize every always-true condition, so write the WHERE clause precisely; the real backstop is the row limit.
- More than 100 affected rows results in `ROW_LIMIT_EXCEEDED`.
- No plan is created when 0 rows are affected.
- Forbidden: DATABASE/ROLE-level DDL, ALTER SYSTEM, COPY, DO, CALL, VACUUM, SET, LOCK, transaction control statements, CONCURRENTLY, and dangerous functions.

**When more than 100 rows need to be changed:**
1. First use `query` to count the exact number of rows and tell the user.
2. Let the user choose between two approaches:
   - Batch by primary-key range, at most 100 rows per batch, for example `where id between 1 and 100 and <original condition>`. Every batch needs the user's approval.
   - With the user's explicit consent, add `--max-rows N` (N at most 10000). In this case the risk is HIGH, and approval requires typing the table name.

## Output parsing essentials

- Always add `-f json` when programmatic parsing is needed. The output is an array of objects, and the column order is preserved:
  - Numbers (including bigint, numeric) are output as JSON numbers.
  - json/jsonb columns are embedded directly as JSON.
  - NULL is output as `null`.
  - Duplicate column names are named `a`, `a-2` in order.
- stdout is a valid result only when the exit code is 0. When the exit code is non-zero, read stderr:
  - First line: `error[CODE]: message`.
  - The indented lines in between are PostgreSQL's DETAIL, HINT, LINE.
  - The last line `hint:` says what to do next.
- Exit code meanings:

  | Exit code | Meaning |
  |---|---|
  | 1 | parameter error |
  | 2 | login problem |
  | 3 | SQL error |
  | 4 | blocked by the guard or human confirmation required |
  | 5 | connection problem |
  | 6 | timeout or interrupted |
  | 7 | commit outcome unknown (`COMMIT_UNKNOWN`): do not retry, verify the data first |

- The language of server error messages depends on the database locale and may not be English (e.g. Chinese). Classify errors by SQLSTATE and error CODE.

## Common recipes

```bash
# estimated row count (no table scan) / exact count
pgadmin-cli query -d 'S/db' -f json "select reltuples::bigint as est from pg_class where oid = 'sales.t_order'::regclass"
pgadmin-cli query -d 'S/db' -f json "select count(*) from sales.t_order where status = 1"
# find the tables that contain a column name
pgadmin-cli query -d 'S/db' -f json "select table_schema, table_name from information_schema.columns where column_name ilike '%phone%'"
# sample the latest data
pgadmin-cli query -d 'S/db' -f json --limit 20 "select * from sales.t_order order by id desc"
# list plans awaiting approval on this machine
pgadmin-cli plans ls -f json
```
