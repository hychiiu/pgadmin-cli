package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"pgadmin-cli/internal/pgadmin"
	"pgadmin-cli/internal/sqlguard"
)

// fakePgAdmin answers the Query Tool endpoints; every query returns one row
// with the given server_version_num and server_version.
func fakePgAdmin(t *testing.T, num, version string, queries *atomic.Int32) *pgadmin.QueryTool {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasPrefix(r.URL.Path, "/sqleditor/query_tool/start/"):
			queries.Add(1)
			_, _ = w.Write([]byte(`{"success":1}`))
		case strings.HasPrefix(r.URL.Path, "/sqleditor/poll/"):
			row, _ := json.Marshal([][]string{{num, version}})
			_, _ = w.Write([]byte(`{"success":1,"data":{"status":"Success","rows_affected":1,"result":` + string(row) +
				`,"colinfo":[{"name":"num","type_code":25},{"name":"version","type_code":25}]}}`))
		default: // initialize, auto_commit, auto_rollback
			_, _ = w.Write([]byte(`{"success":1}`))
		}
	}))
	t.Cleanup(srv.Close)
	c := pgadmin.New(&pgadmin.Session{URL: srv.URL, Cookies: map[string]string{}}, pgadmin.Options{})
	q, err := c.OpenQueryTool(context.Background(), pgadmin.Server{Name: "S"}, pgadmin.Database{Name: "db"})
	if err != nil {
		t.Fatal(err)
	}
	return q
}

func TestCheckServerSupports(t *testing.T) {
	a := &App{}
	ctx := context.Background()
	analyze := func(sql string) *sqlguard.Analysis {
		an, err := sqlguard.Analyze(sql)
		if err != nil || an.Code != "" {
			t.Fatalf("%q: %v %s", sql, err, an.Reason)
		}
		return an
	}

	var n atomic.Int32
	q := fakePgAdmin(t, "140009", "14.9", &n)
	if err := a.checkServerSupports(ctx, q, analyze("select * from t")); err != nil || n.Load() != 0 {
		t.Fatalf("plain statement: err=%v, version queries=%d (want none)", err, n.Load())
	}

	err := a.checkServerSupports(ctx, q, analyze("merge into t using s on t.id = s.id when matched then update set a = s.a"))
	ce, ok := err.(*CLIError)
	if !ok || ce.Code != "UNSUPPORTED_SYNTAX" || ce.Exit() != ExitSQL {
		t.Fatalf("MERGE on 14.9: got %v", err)
	}
	if ce.Msg != "MERGE requires PostgreSQL 15 or later; the server runs 14.9" || !strings.Contains(ce.Hint, "ON CONFLICT") {
		t.Fatalf("MERGE message: %q / %q", ce.Msg, ce.Hint)
	}

	q16 := fakePgAdmin(t, "160004", "16.4", &n)
	if err := a.checkServerSupports(ctx, q16, analyze("select json_object('a': 1)")); err != nil {
		t.Fatalf("JSON_OBJECT on 16.4: %v", err)
	}
	err = a.checkServerSupports(ctx, q16, analyze("select json_value('{}', '$.a')"))
	if ce, ok := err.(*CLIError); !ok || ce.Code != "UNSUPPORTED_SYNTAX" || !strings.Contains(ce.Hint, "PostgreSQL 16") {
		t.Fatalf("JSON_VALUE on 16.4: got %v", err)
	}
}
