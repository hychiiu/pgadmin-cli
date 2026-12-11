package app

import (
	"reflect"
	"testing"
)

func TestParseArgsInterleavedAndDoubleDash(t *testing.T) {
	specs := []flagSpec{dbFlag, formatFlag, {Name: "limit", Kind: strFlag}, {Name: "dry-run", Kind: boolFlag}}
	p, err := parseArgs("query", []string{"select 1", "-d", "S/db", "--limit=5", "-f", "json", "--dry-run", "--", "--not-a-flag"}, specs)
	if err != nil {
		t.Fatal(err)
	}
	if p.str("db") != "S/db" || p.str("limit") != "5" || p.str("format") != "json" || !p.has("dry-run") {
		t.Fatalf("flags = %v %v", p.flags, p.set)
	}
	if want := []string{"select 1", "--not-a-flag"}; !reflect.DeepEqual(p.args, want) {
		t.Fatalf("args = %q, want %q", p.args, want)
	}
}

func TestParseArgsSQLStartingWithComment(t *testing.T) {
	sql := "-- monthly report\nselect 1"
	p, err := parseArgs("query", []string{sql, "--db=Prod PG/crm"}, []flagSpec{dbFlag})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(p.args, []string{sql}) || p.str("db") != "Prod PG/crm" {
		t.Fatalf("args = %q, db = %q", p.args, p.str("db"))
	}
}

func TestParseArgsErrors(t *testing.T) {
	for _, in := range [][]string{{"--nope"}, {"-d"}, {"--dry-run=x"}} {
		if _, err := parseArgs("exec", in, []flagSpec{dbFlag, {Name: "dry-run", Kind: boolFlag}}); err == nil {
			t.Errorf("parseArgs(%q) succeeded, want error", in)
		}
	}
}

func TestParseCookieInput(t *testing.T) {
	cases := map[string]map[string]string{
		"abc.def==":        {"pga4_session": "abc.def=="},
		"pga4_session=xyz": {"pga4_session": "xyz"},
		"Cookie: a=1; pga4_session=xyz; PGADMIN_LANGUAGE=en": {"a": "1", "pga4_session": "xyz", "PGADMIN_LANGUAGE": "en"},
		"  \n": nil,
	}
	for in, want := range cases {
		if got := parseCookieInput(in); !reflect.DeepEqual(got, want) {
			t.Errorf("parseCookieInput(%q) = %v, want %v", in, got, want)
		}
	}
}
