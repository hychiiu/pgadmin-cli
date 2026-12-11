package app

const helpOverview = `pgadmin-cli - query PostgreSQL through the pgAdmin 4 web UI (Query Tool API), with write guards.

USAGE
  pgadmin-cli <command> [flags] [args]

SESSION
  auth login        log in with pgAdmin email/password (saved session cookie, not the password)
  auth set-cookie   reuse a browser session (pga4_session cookie), e.g. for SSO/MFA logins
  auth status       show URL, login state, default database, write-guard state
  auth logout       log out and forget the session

BROWSE (read-only)
  dbs [server]      list servers and databases registered in pgAdmin ("Server/db" targets)
  use <Server/db>   set the default database (use --clear to unset)
  tables [pattern]  list tables/views (pattern: 'sales.*', '%order%')
  describe <table>  columns, constraints, indexes, foreign keys, triggers

QUERY (read-only, always inside BEGIN READ ONLY ... ROLLBACK)
  query <sql>       run one SELECT/EXPLAIN/SHOW/WITH ... statement

WRITE (preview first, then human approval)
  exec <sql>        dry-run an INSERT/UPDATE/DELETE/DDL, show the preview, create a plan
  approve <id>      human only: re-check, confirm twice (+ write passphrase) and commit
  plans ls|show|rm  list / show / remove pending plans

GUARD (human only)
  guard init|passwd|status   set / change the write passphrase, show guard state
  lock [Server/db]           block all writes to a database (no passphrase needed)
  unlock [Server/db]         lift a lock (needs the write passphrase)

OTHER
  help [command]    help for a command; 'help agent' for AI agents; 'help exit-codes'
  version           print the version

GLOBAL FLAGS
  --url URL         pgAdmin base URL (default: $PGADMIN_URL, then the saved URL)
  --insecure        skip TLS certificate verification (self-signed pgAdmin)
  --no-proxy        ignore HTTP(S)_PROXY for pgAdmin requests
  --timeout DUR     statement timeout, e.g. 30s, 5m (default 30s)
  -h, --help        help for the command

ENVIRONMENT
  PGADMIN_URL, PGADMIN_EMAIL, PGADMIN_PASSWORD   login (auto re-login when the session expires;
                                                 a failing credential set is never retried)
  PGADMIN_DB                                     default target (overrides 'use')
  PGADMIN_DB_PASSWORD[_<SERVER>]                 database password when pgAdmin asks for one
  PGADMIN_CLI_HOME                               state directory (default ~/.pgadmin-cli)
  PGADMIN_USER_AGENT                             browser User-Agent for 'auth set-cookie'
  PGADMIN_INSECURE=1, PGADMIN_NO_PROXY=1

SQL INPUT (query/exec): exactly one of: a quoted argument, --file F, or stdin (pipe or --file -).
OUTPUT: stdout carries data only; errors go to stderr as 'error[CODE]: ...' plus 'hint: ...'.
`

var helpTopics = map[string]string{
	"auth": `USAGE
  pgadmin-cli auth login [--url URL] [--email E] [--password-stdin] [--insecure] [--no-proxy]
  pgadmin-cli auth set-cookie ['<pga4_session value>' | 'Cookie: a=b; pga4_session=...'] [--user-agent UA]   (or via stdin)
  pgadmin-cli auth status
  pgadmin-cli auth logout

login reads the password from $PGADMIN_PASSWORD, --password-stdin, or the terminal (hidden).
It tries exactly once: pgAdmin locks accounts after repeated failures.
The URL, email, --insecure and --no-proxy are remembered in ~/.pgadmin-cli/config.json;
only the session cookie is stored (session.json, mode 0600), never the password.

set-cookie is for SSO/OAuth/MFA logins: log in with a browser, copy the pga4_session cookie
(DevTools > Application > Cookies) and pass it here. pgAdmin binds a session to the client's
User-Agent (and usually IP), so also pass the browser's UA: evaluate navigator.userAgent in the
DevTools console and give it via --user-agent (or $PGADMIN_USER_AGENT). The CLI must reach
pgAdmin from the same public IP as the browser.

EXAMPLES
  pgadmin-cli auth login --url https://pgadmin.example.com --email me@example.com
  echo "$PW" | pgadmin-cli auth login --url https://pgadmin.example.com --email me@example.com --password-stdin
  pgadmin-cli auth status
`,
	"dbs": `USAGE
  pgadmin-cli dbs [server] [-f table|json|csv]

Lists the servers registered in pgAdmin and their databases. The 'target' column is the value
for -d / 'use'. Servers pgAdmin is not connected to are connected on the fly when no password
is needed or $PGADMIN_DB_PASSWORD_<SERVER> / $PGADMIN_DB_PASSWORD is set; otherwise they show as
'server not connected'. Pass the server name to connect it interactively (password prompt).
pgAdmin keeps the connection for the rest of the login session.
`,
	"use": `USAGE
  pgadmin-cli use 'Server/db'     set the default target
  pgadmin-cli use                 print the default target
  pgadmin-cli use --clear         remove the default

Targets are '<pgAdmin server name>/<database>' (split at the last '/'); a bare server name means
its maintenance database. -d on any command, or $PGADMIN_DB, overrides the default.
`,
	"tables": `USAGE
  pgadmin-cli tables [pattern] [-s schema] [-d Server/db] [--limit N] [-f table|json|csv]

Lists tables, partitioned tables, views, materialized views and foreign tables outside the system
schemas, with estimated row counts, total size and comment. Patterns are case-insensitive;
'*' and '%' match any text. 'sales.*' limits to schema sales. Default --limit 1000.
`,
	"describe": `USAGE
  pgadmin-cli describe <table> [-d Server/db] [-f table|json|csv]

Shows columns (type, nullable, default, comment), constraints, indexes, foreign keys that reference
the table, triggers and, for views, the view definition. Quote mixed-case names: '"MyTable"'.
-f csv prints only the column list; -f json prints one object with all sections.
`,
	"query": `USAGE
  pgadmin-cli query '<sql>' [-d Server/db] [--limit N] [-f table|json|csv]
  pgadmin-cli query --file q.sql
  cat q.sql | pgadmin-cli query

Runs exactly one read-only statement (SELECT, WITH ... SELECT, VALUES, TABLE, EXPLAIN, SHOW).
The statement is parsed with the PostgreSQL parser first; writes, multiple statements,
SELECT ... FOR UPDATE, EXPLAIN ANALYZE of writes and server-side side-effect functions are rejected.
It then runs inside BEGIN READ ONLY with statement/lock timeouts and is always rolled back.
The parser knows PostgreSQL 17 syntax; constructs the server is too old for (e.g. MERGE on 14)
are refused before execution with UNSUPPORTED_SYNTAX.

ROW LIMIT: --limit N (default 100, max 10000). Top-level SELECTs are capped so pgAdmin never
loads more than N+1 rows: "LIMIT N+1" is appended to your text, or a larger LIMIT value is
replaced in place, so line numbers and positions in server errors match your SQL. When cut off, the last stdout line of table output is
'... truncated at N rows'; for json/csv the notice goes to stderr so stdout stays parseable.

FORMATS: table (aligned, NULL shown as NULL), json (array of objects, column order kept, numbers
and json columns typed), csv (RFC 4180, NULL as empty field).
`,
	"exec": `USAGE
  pgadmin-cli exec '<sql>' [-d Server/db] [--dry-run] [--max-rows N] [--preview-rows N] [-f table|json]
  pgadmin-cli exec --file change.sql

Runs ONE INSERT/UPDATE/DELETE or allowed DDL statement in two phases:

 1. PREVIEW (always): the statement is executed in a transaction that is rolled back.
    Shown: target, statement, affected rows, risk, warnings (triggers that fire, ON DELETE CASCADE
    foreign keys, dependent views, rows removed by DROP/TRUNCATE) and sample data:
      UPDATE: before/after per changed column, keyed by primary key
      DELETE: the rows that would be deleted        INSERT: the rows that would be inserted
 2. APPROVAL:
    - no terminal (agents, scripts): the preview is printed, a plan is saved, and the command exits
      with code 4 and error CONFIRM_REQUIRED. A human then runs 'pgadmin-cli approve <id>'.
    - in a terminal: confirmation 1 (type "yes", or the table name for HIGH risk) and
      confirmation 2 (the write passphrase), then commit.

HARD RULES (cannot be overridden by flags)
  - one statement per call; UPDATE/DELETE need a WHERE clause that is not a constant expression
    (WHERE true, WHERE 1=1 are rejected; always-true conditions such as "id IS NOT NULL" cannot be
    detected, so --max-rows is the real limit)
  - more than --max-rows affected rows (default 100, max 10000) -> ROW_LIMIT_EXCEEDED
  - blocked: DROP/CREATE/ALTER DATABASE, roles, ALTER SYSTEM, COPY, DO, CALL, VACUUM, SET, LOCK,
    transaction control, CONCURRENTLY, dangerous functions (pg_terminate_backend, lo_*, dblink, ...)
  - writes need an initialized write guard and an unlocked database; a locked database also
    refuses --dry-run
  - at commit time the target rows are fingerprinted again (ctid set) and the affected row count must
    equal the approved count; otherwise everything is rolled back (PLAN_DRIFT)

RISK: HIGH for DDL, more than 100 rows, or ON DELETE CASCADE; otherwise LOW.
--dry-run only previews (works without the write guard). 0 affected rows creates no plan.
NOTE: the preview really executes the statement and rolls it back. It takes the same locks (DDL
such as ALTER TABLE/CREATE INDEX may hold them for up to --timeout and rewrite or scan the table),
fires triggers and consumes sequence values. Side effects outside the transaction (e.g. a trigger
calling dblink) are not undone.
If the answer to COMMIT is lost (network, timeout), the result is COMMIT_UNKNOWN (exit 7): the
change may or may not be applied - check the data before running anything again.
`,
	"approve": `USAGE
  pgadmin-cli approve <plan-id>

Human only (needs an interactive terminal). Re-runs the dry run and discards the plan if the data
changed since the preview, shows the fresh preview, asks confirmation 1 and the write passphrase,
then commits with a final fingerprint/row-count check. Plans are single-use and expire after 30
minutes. 3 wrong passphrases lock approvals for 5 minutes and discard the plan. An empty passphrase
or Ctrl-C aborts without counting as a wrong attempt.
Only the statement and target are taken from the plan file; risk level, kind and confirmation word
are recomputed from the fresh dry run. Plans with out-of-range fields are discarded (PLAN_INVALID).
`,
	"plans": `USAGE
  pgadmin-cli plans [ls] [-f table|json|csv]
  pgadmin-cli plans show <id>
  pgadmin-cli plans rm <id>

'plans show' prints the re-analysed statement, then the preview as recorded at plan creation
(unverified - 'approve' re-runs the dry run against current data).
`,
	"guard": `USAGE
  pgadmin-cli guard init      set the write passphrase (human, terminal only; once)
  pgadmin-cli guard passwd    change it (needs the current passphrase)
  pgadmin-cli guard status    show guard state, pending plans and the audit log path

The write passphrase is a separate secret (not the pgAdmin or database password). Only an argon2id
hash is stored. It is read from the terminal only - never from flags, stdin or environment - so an
agent cannot supply it. All write attempts and approvals are appended to ~/.pgadmin-cli/audit.log.
`,
	"lock": `USAGE
  pgadmin-cli lock [Server/db]      block exec (including --dry-run) and approve for a database
  pgadmin-cli unlock [Server/db]    lift the lock (terminal + write passphrase)
`,
	"exit-codes": `EXIT CODES
  0  success
  1  usage/config error          USAGE, CONFIG, NOT_FOUND, USE_QUERY, EMPTY_SQL, STATE
  2  pgAdmin login               NOT_LOGGED_IN, AUTH_EXPIRED, LOGIN_FAILED, LOGIN_SKIPPED
  3  SQL error                   SQL_ERROR, SQL_SYNTAX, UNSUPPORTED_SYNTAX
  4  blocked by guard            READ_ONLY_VIOLATION, FORBIDDEN_STATEMENT, FORBIDDEN_FUNCTION,
                                 MULTI_STATEMENT, NO_WHERE, ROW_LIMIT_EXCEEDED, CONFIRM_REQUIRED,
                                 DB_LOCKED, GUARD_NOT_INITIALIZED, TTY_REQUIRED, PLAN_EXPIRED,
                                 PLAN_DRIFT, PLAN_NOT_FOUND, PLAN_INVALID, PASSPHRASE_LOCKED,
                                 CONFIRM_REJECTED
  5  connection                  PGADMIN_UNREACHABLE, PGADMIN_PROTOCOL, DB_PASSWORD_REQUIRED,
                                 DB_CONNECT_FAILED, SESSION_BUSY
  6  timeout                     QUERY_TIMEOUT, LOCK_TIMEOUT, INTERRUPTED
  7  commit outcome unknown      COMMIT_UNKNOWN (the change may have been applied: check, do not retry)

stderr format:
  error[CODE]: message
    optional detail lines (PostgreSQL DETAIL/HINT/LINE)
  hint: what to do next
`,
	"agent": `GUIDE FOR AI AGENTS

1. Check the session:   pgadmin-cli auth status        (exit 2 -> ask the human to log in)
2. Find the database:   pgadmin-cli dbs -f json          then pass -d 'Server/db' (or rely on 'use')
3. Explore:             pgadmin-cli tables -f json ; pgadmin-cli describe schema.table -f json
4. Read:                pgadmin-cli query 'SELECT ...' -f json --limit 200
                        stdout is pure data; a truncation notice goes to stderr for json/csv.
5. Write:               pgadmin-cli exec 'UPDATE ... WHERE ...'
                        -> exit 4 + CONFIRM_REQUIRED and a plan id. This is the expected outcome.
                        Show the printed preview to the user and ask them to run, in their terminal:
                            pgadmin-cli approve <plan-id>
                        You cannot approve: approval needs an interactive terminal and the write
                        passphrase, which only the human knows. Do not try to work around this.
                        Use --dry-run to only look at the effect of a statement. A dry run really
                        executes the statement (then rolls back) and takes locks: do not use it
                        for DDL on busy production tables without asking the user.
                        Exit 7 (COMMIT_UNKNOWN): never retry; tell the user to check the data.

Rules: one statement per call; UPDATE/DELETE must have a WHERE; no transaction control (each call
is its own transaction); stay below --max-rows (default 100) or split the change.
On errors read the 'error[CODE]' line and follow the 'hint:' line. Never loop on LOGIN_FAILED.
Exit codes: pgadmin-cli help exit-codes
`,
}

func helpText(topic string) string {
	if topic == "" {
		return helpOverview
	}
	switch topic {
	case "unlock":
		topic = "lock"
	case "exit-code", "exitcodes":
		topic = "exit-codes"
	case "agents", "ai":
		topic = "agent"
	}
	if t, ok := helpTopics[topic]; ok {
		return t
	}
	if topic == "version" {
		return "USAGE\n  pgadmin-cli version\n"
	}
	return ""
}
