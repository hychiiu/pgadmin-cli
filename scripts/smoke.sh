#!/usr/bin/env bash
# Read-only smoke test against a real pgAdmin. Usage:
#   scripts/smoke.sh 'Server/db' [table]
# Requires a logged-in session (pgadmin-cli auth login) or PGADMIN_EMAIL/PGADMIN_PASSWORD.
# Writes nothing: exec is only used with --dry-run.
set -uo pipefail
B="${PGADMIN_CLI:-pgadmin-cli}"
DB="${1:?usage: smoke.sh 'Server/db' [table]}"
TBL="${2:-}"
pass=0; fail=0
check() { # name expected_exit cmd...
  local name="$1" want="$2"; shift 2
  local out; out="$("$@" 2>&1)"; local got=$?
  if [ "$got" = "$want" ]; then pass=$((pass+1)); echo "ok   $name"
  else fail=$((fail+1)); echo "FAIL $name (exit $got, want $want)"; echo "$out" | head -5 | sed 's/^/     /'; fi
}
check "version"              0 "$B" version
check "auth status"          0 "$B" auth status
check "dbs"                  0 "$B" dbs
check "dbs json"             0 "$B" dbs -f json
check "tables"               0 "$B" tables -d "$DB" --limit 20
check "query select"         0 "$B" query -d "$DB" "select current_database(), version()"
check "query json"           0 "$B" query -d "$DB" -f json "select 1 as n, now() as t, '{\"a\":1}'::jsonb as j"
check "query stdin"          0 sh -c "echo 'select 42' | $B query -d '$DB'"
check "query truncation"     0 "$B" query -d "$DB" --limit 3 "select generate_series(1,10)"
check "readonly blocks DML"  4 "$B" query -d "$DB" "delete from pg_class where false"
check "multi statement"      4 "$B" query -d "$DB" "select 1; select 2"
check "sql error"            3 "$B" query -d "$DB" "select * from no_such_table_xyz"
check "syntax error"         3 "$B" query -d "$DB" "selec 1"
check "timeout"              6 "$B" query -d "$DB" --timeout 1s "select pg_sleep(3)"
check "danger func blocked"  4 "$B" query -d "$DB" "select pg_terminate_backend(0)"
check "exec no where"        4 "$B" exec -d "$DB" --dry-run "delete from no_such_table_xyz"
check "exec create dry-run"  0 "$B" exec -d "$DB" --dry-run "create table pgadmin_cli_smoke(id int primary key)"
if [ -n "$TBL" ]; then
  check "describe $TBL"      0 "$B" describe -d "$DB" "$TBL"
  check "query $TBL"         0 "$B" query -d "$DB" --limit 5 "select * from $TBL"
fi
echo "passed: $pass, failed: $fail"
[ "$fail" = 0 ]
