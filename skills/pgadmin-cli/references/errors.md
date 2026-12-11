# Error codes and how to handle them

stderr has the following format:

```
error[CODE]: message
  (optional) DETAIL / HINT / LINE lines returned by PostgreSQL
hint: suggested next step
```

Handling principles:
- First use the CODE to decide which kind of problem it is, then use the `hint:` line to decide the next step.
- For cases marked "hand over to the user" in the tables below, pass the error and hint on to the user verbatim, then stop and wait; do not retry on your own.

## Exit code 1: parameter or configuration error

| CODE | Meaning | How to handle |
|---|---|---|
| `USAGE` | The command or a parameter is wrong | Run `pgadmin-cli help <cmd>` to check the usage, fix it, and retry |
| `CONFIG` / `STATE` | Problem with the configuration file or state directory | Hand over to the user |
| `NOT_FOUND` | The server, database, or table does not exist (it may have been renamed) | Search again with `dbs` and `tables`; if still unclear, ask the user |
| `USE_QUERY` | A read-only statement was run with `exec` | Use `query` instead |
| `EMPTY_SQL` | No SQL was received | Check the argument, the `--file` path, and stdin |

## Exit code 2: pgAdmin login

| CODE | Meaning | How to handle |
|---|---|---|
| `NOT_LOGGED_IN` / `AUTH_EXPIRED` | Not logged in, or the session has expired | Hand over to the user and ask them to run `pgadmin-cli auth login` in a terminal. After the login is done, run the original command once more |
| `LOGIN_FAILED` | Wrong user name or password | **Stop immediately** and hand over to the user. Retrying may cause pgAdmin to lock the account |
| `LOGIN_SKIPPED` | The credentials in the environment variables failed before, so automatic login was skipped | **Stop immediately** and hand over to the user to fix the credentials or log in manually |

## Exit code 3: SQL error

| CODE | Meaning | How to handle |
|---|---|---|
| `SQL_SYNTAX` | The CLI reported a syntax error while parsing the SQL; the SQL was not sent to the database | Fix it according to PostgreSQL syntax and retry |
| `UNSUPPORTED_SYNTAX` | The statement uses syntax newer than the server (the CLI parses PostgreSQL 17 syntax; e.g. `MERGE` needs 15+, SQL/JSON functions 16+/17+). It was refused before being sent | Rewrite it with syntax the server supports, as the `hint:` line suggests (e.g. replace `MERGE` with `INSERT ... ON CONFLICT`, `UPDATE ... FROM` or `DELETE ... USING`). Do not retry the same statement |
| `SQL_ERROR` | The database reported an error during execution; the message includes the SQLSTATE | Fix the SQL using the DETAIL, the LINE, and the position marked by `^`. Common SQLSTATEs:<br>• 42P01: table does not exist<br>• 42703: column does not exist<br>Check the table structure with `describe` before changing it. A 23xxx (constraint violation) means the data does not satisfy a constraint, which you need to tell the user |

Note: error messages returned by the server may be in another language (e.g. Chinese); go by the SQLSTATE.

## Exit code 4: blocked by the guard or human confirmation required

| CODE | Meaning | How to handle |
|---|---|---|
| `CONFIRM_REQUIRED` | **Normal result**: the plan has been created | Show the preview and the `approve <id>` command to the user using the template in SKILL.md, then stop and wait |
| `READ_ONLY_VIOLATION` | A write appeared in `query`, e.g. `nextval()` or a function that writes data | If data really needs to be written, use `exec` instead; otherwise find a read-only way to write it |
| `MULTI_STATEMENT` | Several statements were passed at once | Split them into separate calls |
| `NO_WHERE` | UPDATE or DELETE lacks a valid WHERE condition | Add a precise WHERE. Do not get around it with an always-true condition |
| `ROW_LIMIT_EXCEEDED` | The number of affected rows exceeds `--max-rows` | First count the actual rows and tell the user, then let the user choose between two options:<br>• run in batches by primary key<br>• with the user's consent, add `--max-rows` to raise the limit |
| `FORBIDDEN_STATEMENT` / `FORBIDDEN_FUNCTION` | The statement or function is forbidden by CLI policy | Do not look for an alternative way to write it. Tell the user it has to be run by a DBA or by the user themselves in pgAdmin |
| `GUARD_NOT_INITIALIZED` | The write passphrase has not been set yet | Ask the user to run `pgadmin-cli guard init`. In the meantime, `--dry-run` previews still work |
| `DB_LOCKED` | The database is locked; writes and dry runs are forbidden | Tell the user and let the user decide whether to unlock it. Do not suggest unlocking on your own |
| `TTY_REQUIRED` | This step must be done by a human in a terminal | Hand over to the user. Do not emulate a terminal |
| `PLAN_DRIFT` | The data changed after the plan was created | Run `exec` again to generate a new preview, then ask the user to approve it |
| `PLAN_EXPIRED` / `PLAN_NOT_FOUND` | The plan has expired (30 minutes), has already been used, or does not exist | Run `exec` again |
| `PLAN_INVALID` | The plan file has abnormal fields (time, row limit, etc. out of range) and was discarded | Run `exec` again. Do not read or modify plan files |
| `CONFIRM_REJECTED` | The user rejected it at a confirmation step, or pressed Enter on an empty passphrase or Ctrl-C | Do not resubmit the same statement. Ask the user for the reason or how it should be adjusted |
| `PASSPHRASE_LOCKED` / `PASSPHRASE_WRONG` | Wrong passphrase entered | Hand over to the user. After the 5-minute lockout, `exec` has to be run again |

## Exit code 5: connection problem

| CODE | Meaning | How to handle |
|---|---|---|
| `PGADMIN_UNREACHABLE` | pgAdmin cannot be reached | Check the URL, the network, and the proxy. You can suggest that the user try `--no-proxy`, or `--insecure` for self-signed certificates |
| `PGADMIN_PROTOCOL` | pgAdmin returned unexpected content (wrong URL or incompatible version) | Hand over to the user, including the URL; if necessary, ask the user to set `PGADMIN_CLI_DEBUG=1` and reproduce |
| `DB_PASSWORD_REQUIRED` | pgAdmin needs the database password | Ask the user to run `pgadmin-cli dbs '<server name>'` in a terminal and enter the password. Do not ask for the password in the conversation |
| `DB_CONNECT_FAILED` | Database connection failed (wrong password, database down, etc.) | Hand over to the user |
| `SESSION_BUSY` | Another pgadmin-cli command is using the session | Wait a few seconds and retry once. Avoid concurrent calls |

## Exit code 6: timeout or interruption

| CODE | Meaning | How to handle |
|---|---|---|
| `QUERY_TIMEOUT` | statement_timeout was exceeded | First optimize the SQL (add filters, use indexes, switch to aggregation). If it really needs more time, raise `--timeout` moderately |
| `LOCK_TIMEOUT` | Waited more than 5 seconds for a lock, usually blocked by another transaction | Retry later, and tell the user there is lock contention |
| `INTERRUPTED` | The command was interrupted by Ctrl-C or a signal; the transaction was rolled back | Decide whether to run it again based on the user's intent |

## Exit code 7: commit outcome unknown

| CODE | Meaning | How to handle |
|---|---|---|
| `COMMIT_UNKNOWN` | COMMIT was sent but no response was received (network interruption, timeout). The change **may already have been applied** | **Never retry**, and do not run `exec` again. First use `query` to check the current data of the target rows, tell the user the result, and let the user decide the next step |
