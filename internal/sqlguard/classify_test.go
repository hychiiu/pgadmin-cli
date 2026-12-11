package sqlguard

import (
	"strings"
	"testing"
)

func TestAnalyze(t *testing.T) {
	cases := []struct {
		sql   string
		class Class
		code  string
	}{
		{"select * from t", ClassRead, ""},
		{"  SELECT 1;  ", ClassRead, ""},
		{"with x as (select 1) select * from x", ClassRead, ""},
		{"values (1),(2)", ClassRead, ""},
		{"table t", ClassRead, ""},
		{"show search_path", ClassRead, ""},
		{"explain select * from t", ClassRead, ""},
		{"explain update t set a=1 where id=1", ClassRead, ""},
		{"explain analyze select 1", ClassRead, ""},
		{"explain (analyze, buffers) delete from t where id=1", ClassForbidden, CodeForbidden},
		{"explain (analyze false) delete from t where id=1", ClassRead, ""},
		{"select 1; select 2", ClassForbidden, CodeMulti},
		{"select 1; -- trailing comment", ClassRead, ""},
		{"/* x; */ select ';' as s", ClassRead, ""},
		{"select * from t for update", ClassRead, CodeForbidden},
		{"select * into t2 from t", ClassDDL, ""},
		{"with d as (delete from t where id=1 returning *) select * from d", ClassDML, CodeForbidden},
		{"select pg_terminate_backend(123)", ClassRead, CodeDangerFunc},
		{"select * from t where x = (select set_config('a','b',false))", ClassRead, CodeDangerFunc},
		{"select dblink_exec('x','drop table t')", ClassRead, CodeDangerFunc},
		{"select pg_try_advisory_lock_shared(1)", ClassRead, CodeDangerFunc},
		{"select pg_catalog.pg_stat_reset()", ClassRead, CodeDangerFunc},
		{"select * from pg_logical_slot_get_changes('s', null, null)", ClassRead, CodeDangerFunc},
		{"update t set a=1 where id=1", ClassDML, ""},
		{"update t set a=1", ClassDML, CodeNoWhere},
		{"update t set a=1 where 1=1", ClassDML, CodeNoWhere},
		{"update t set a=1 where true", ClassDML, CodeNoWhere},
		{"delete from t", ClassDML, CodeNoWhere},
		{"delete from t where 'a'='a' or 2>1", ClassDML, CodeNoWhere},
		{"delete from t where id in (select id from u)", ClassDML, ""},
		{"insert into t(a) values (1)", ClassDML, ""},
		{"insert into t select * from u on conflict do nothing", ClassDML, ""},
		{"with d as (delete from u where id=1 returning id) insert into t select id from d", ClassDML, CodeForbidden},
		{"drop table t", ClassDDL, ""},
		{"truncate t", ClassDDL, ""},
		{"alter table t add column c int", ClassDDL, ""},
		{"create index i on t(a)", ClassDDL, ""},
		{"create index concurrently i on t(a)", ClassForbidden, CodeForbidden},
		{"drop index concurrently i", ClassForbidden, CodeForbidden},
		{"grant select on t to bob", ClassDDL, ""},
		{"comment on table t is 'x'", ClassDDL, ""},
		{"begin", ClassForbidden, CodeForbidden},
		{"commit", ClassForbidden, CodeForbidden},
		{"set role postgres", ClassForbidden, CodeForbidden},
		{"set statement_timeout = 0", ClassForbidden, CodeForbidden},
		{"alter system set work_mem='1GB'", ClassForbidden, CodeForbidden},
		{"drop database crm", ClassForbidden, CodeForbidden},
		{"create role x login password 'p'", ClassForbidden, CodeForbidden},
		{"copy t to program 'rm -rf /'", ClassForbidden, CodeForbidden},
		{"copy t from '/etc/passwd'", ClassForbidden, CodeForbidden},
		{"do $$ begin perform 1; end $$", ClassForbidden, CodeForbidden},
		{"call p()", ClassForbidden, CodeForbidden},
		{"vacuum t", ClassForbidden, CodeForbidden},
		{"lock table t", ClassForbidden, CodeForbidden},
		{"selec 1", ClassForbidden, CodeSyntax},
		{"   ", ClassForbidden, CodeEmpty},
		{"-- only comment", ClassForbidden, CodeEmpty},
	}
	for _, c := range cases {
		a, err := Analyze(c.sql)
		if err != nil {
			t.Fatalf("%q: %v", c.sql, err)
		}
		if a.Class != c.class || a.Code != c.code {
			t.Errorf("%q: got class=%s code=%s (%s), want class=%s code=%s", c.sql, a.Class, a.Code, a.Reason, c.class, c.code)
		}
	}
}

func TestTargetsAndKind(t *testing.T) {
	a, _ := Analyze(`drop table public.t_order, "Weird Name"`)
	if a.Kind != "DROP TABLE" || strings.Join(a.Targets, ",") != `public.t_order,"Weird Name"` {
		t.Fatalf("got %s %v", a.Kind, a.Targets)
	}
	a, _ = Analyze("update sales.region r set name='x' where code='E'")
	if a.Kind != "UPDATE" || a.Targets[0] != "sales.region" {
		t.Fatalf("got %s %v", a.Kind, a.Targets)
	}
	if got := a.SetColumns(); len(got) != 1 || got[0] != "name" {
		t.Fatalf("set cols %v", got)
	}
}

func TestStatementTextStripsSemicolon(t *testing.T) {
	a, _ := Analyze("  update t set a = 1 where id = 2 ;  ")
	if a.SQL != "update t set a = 1 where id = 2" {
		t.Fatalf("got %q", a.SQL)
	}
}

func TestWithLimit(t *testing.T) {
	cases := map[string]string{
		"select * from t":                                         "select * from t\nLIMIT 101",
		"select * from t limit 5":                                 "select * from t limit 5",
		"select * from t limit 500":                               "select * from t limit 101",
		"select * from t LIMIT 500 offset 10":                     "select * from t LIMIT 101 offset 10",
		"select * from t limit all":                               "select * from t limit 101",
		"select * from t limit (500)":                             "select * from t limit (101)",
		"select * from t limit 1e3":                               "select * from t limit 101",
		"select * from t offset 10":                               "select * from t offset 10\nLIMIT 101",
		"select * from t fetch first 500 rows only":               "select * from t fetch first 101 rows only",
		"select a from t union select b from u":                   "select a from t union select b from u\nLIMIT 101",
		"select 1 -- trailing comment":                            "select 1 -- trailing comment\nLIMIT 101",
		"values (1), (2)":                                         "values (1), (2)\nLIMIT 101",
		"show search_path":                                        "show search_path",
		"select * from t order by a fetch first 3 rows with ties": "select * from t order by a fetch first 3 rows with ties",
	}
	for in, want := range cases {
		a, _ := Analyze(in)
		if got := a.WithLimit(101); got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
}

func TestPreviewSQL(t *testing.T) {
	a, _ := Analyze("with s as (select 1 as v) update public.t_order o set status = s.v from s where o.id < 3")
	if got := a.BeforeSQL(); got != `WITH s AS (SELECT 1 AS v) SELECT o.ctid::text AS __pgcli_ctid, o.* FROM public.t_order o, s WHERE o.id < 3` {
		t.Errorf("before: %s", got)
	}
	if got := a.DryRunSQL(); !strings.HasSuffix(got, `update public.t_order o set status = s.v from s where o.id < 3`+"\nRETURNING \"o\".*") {
		t.Errorf("dry-run: %s", got)
	}
	a, _ = Analyze("delete from t_order where id = 1 returning id")
	if got := a.DryRunSQL(); got != `DELETE FROM t_order WHERE id = 1 RETURNING t_order.ctid::text AS __pgcli_ctid, t_order.*` {
		t.Errorf("delete dry-run: %s", got)
	}
	a, _ = Analyze("insert into t(a) values (1)")
	if got := a.DryRunSQL(); got != "insert into t(a) values (1)\nRETURNING \"t\".*" {
		t.Errorf("insert dry-run: %s", got)
	}
}

func TestQuoting(t *testing.T) {
	if QuoteLiteral(`it's`) != `'it''s'` || QuoteLiteral(`a\b`) != `E'a\\b'` {
		t.Fatal("literal")
	}
	if QualifiedLiteral("public.My Tab") != `'"public"."My Tab"'` {
		t.Fatal(QualifiedLiteral("public.My Tab"))
	}
	if n, err := ParseTableArg(`public."My Tab"`); err != nil || n != `public."My Tab"` {
		t.Fatal(n, err)
	}
	if QualifiedLiteral(`public."My Tab"`) != `'"public"."My Tab"'` {
		t.Fatal(QualifiedLiteral(`public."My Tab"`))
	}
	if _, err := ParseTableArg(`t; drop table x`); err == nil {
		t.Fatal("expected error")
	}
}

func TestDottedNames(t *testing.T) {
	a, _ := Analyze(`update "my.schema"."My.Table" set a = 1 where id = 1`)
	if a.Targets[0] != `"my.schema"."My.Table"` {
		t.Fatalf("target %q", a.Targets[0])
	}
	if got := QualifiedLiteral(a.Targets[0]); got != `'"my.schema"."My.Table"'` {
		t.Fatalf("literal %s", got)
	}
	a, _ = Analyze(`drop table "a""b".c, plain`)
	if strings.Join(a.Targets, ",") != `"a""b".c,plain` {
		t.Fatalf("targets %v", a.Targets)
	}
	if got := QualifiedLiteral(a.Targets[0]); got != `'"a""b"."c"'` {
		t.Fatalf("literal %s", got)
	}
}

// The capped query must keep the user's text (and so its line numbers) intact.
func TestWithLimitKeepsPositions(t *testing.T) {
	in := "\n\n  -- monthly report\nselect id,\n       status\n  from t /* big */\n where x = 1\n limit 5000;\n"
	a, _ := Analyze(in)
	got := a.WithLimit(101)
	want := "-- monthly report\nselect id,\n       status\n  from t /* big */\n where x = 1\n limit 101"
	if got != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
	a, _ = Analyze("select id,\n  bad_col\nfrom t")
	if got := a.WithLimit(101); !strings.HasPrefix(got, "select id,\n  bad_col\nfrom t") {
		t.Fatalf("original text not kept as prefix: %q", got)
	}
}

func TestDryRunAppendsReturning(t *testing.T) {
	a, _ := Analyze("delete from sales.\"Order\" o\n where o.id = 1")
	want := "delete from sales.\"Order\" o\n where o.id = 1\nRETURNING \"o\".ctid::text AS \"__pgcli_ctid\", \"o\".*"
	if got := a.DryRunSQL(); got != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
	a, _ = Analyze(`update "user" set name = 'x' where id = 2`)
	if got := a.DryRunSQL(); !strings.HasSuffix(got, "\nRETURNING \"user\".*") {
		t.Fatalf("reserved-word table: %q", got)
	}
}

func TestMinServerVersion(t *testing.T) {
	cases := []struct {
		sql     string
		version int
		feature string
	}{
		{"select * from t", 0, ""},
		{"update t set a = 1 where id = 1", 0, ""},
		{"merge into t using s on t.id = s.id when matched then update set a = s.a", 150000, "MERGE"},
		{"merge into t using s on t.id = s.id when matched then delete returning t.*", 170000, "MERGE ... RETURNING"},
		{"merge into t using s on t.id = s.id when not matched by source then delete", 170000, "MERGE ... WHEN NOT MATCHED BY SOURCE"},
		{"create unique index i on t (a) nulls not distinct", 150000, "NULLS NOT DISTINCT"},
		{"create table t (a int unique nulls not distinct)", 150000, "NULLS NOT DISTINCT"},
		{"alter table t set access method heap", 150000, "ALTER TABLE ... SET ACCESS METHOD"},
		{"select json_object('a': 1)", 160000, "JSON_OBJECT()"},
		{"select json_array(1, 2)", 160000, "JSON_ARRAY()"},
		{"select '{}' is json", 160000, "IS JSON"},
		{"select json_arrayagg(a) from t", 160000, "JSON_ARRAYAGG()"},
		{"select * from json_table('[1]', '$[*]' columns (v int path '$'))", 170000, "JSON_TABLE()"},
		{"select json_value('{\"a\":1}', '$.a')", 170000, "JSON_QUERY()/JSON_VALUE()/JSON_EXISTS()"},
		{"select json('{}')", 170000, "JSON()"},
		{"explain (generic_plan) select * from t where id = $1", 160000, "EXPLAIN (GENERIC_PLAN)"},
		{"explain (memory) select 1", 170000, "EXPLAIN (MEMORY)"},
	}
	for _, c := range cases {
		a, err := Analyze(c.sql)
		if err != nil {
			t.Fatalf("%q: %v", c.sql, err)
		}
		if a.MinServer != c.version || a.MinFeature != c.feature {
			t.Errorf("%q: got %d %q, want %d %q", c.sql, a.MinServer, a.MinFeature, c.version, c.feature)
		}
	}
	if VersionString(150000) != "15" || VersionString(140009) != "14.9" {
		t.Fatal(VersionString(150000), VersionString(140009))
	}
}
