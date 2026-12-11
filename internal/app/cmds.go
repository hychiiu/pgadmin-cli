package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/term"

	"pgadmin-cli/internal/output"
	"pgadmin-cli/internal/pgadmin"
	"pgadmin-cli/internal/sqlguard"
	"pgadmin-cli/internal/tty"
)

// ---------- auth ----------

func cmdAuth(a *App, ctx context.Context) error {
	if len(a.p.args) == 0 {
		return usageErr("auth", "missing subcommand (login, set-cookie, status, logout)")
	}
	sub, rest := a.p.args[0], a.p.args[1:]
	switch sub {
	case "login":
		return authLogin(a, ctx)
	case "set-cookie":
		return authSetCookie(a, ctx, rest)
	case "status":
		return authStatus(a, ctx)
	case "logout":
		return authLogout(a, ctx)
	}
	return usageErr("auth", "unknown auth subcommand %q", sub)
}

func (a *App) rememberConn(u string) {
	a.cfg.URL = u
	if a.p.has("insecure") {
		a.cfg.Insecure = true
	}
	if a.p.has("no-proxy") {
		a.cfg.NoProxy = true
	}
}

func authLogin(a *App, ctx context.Context) error {
	u, err := a.baseURL()
	if err != nil {
		return err
	}
	email := firstNonEmpty(a.p.str("email"), os.Getenv("PGADMIN_EMAIL"), a.cfg.Email)
	var pw string
	var t *tty.TTY
	if a.p.has("password-stdin") {
		b, err := io.ReadAll(io.LimitReader(a.Stdin, 4096))
		if err != nil {
			return errf("USAGE", "", "read password from stdin: %v", err)
		}
		pw = strings.TrimRight(string(b), "\r\n")
	} else if pw = os.Getenv("PGADMIN_PASSWORD"); pw == "" {
		if t, err = tty.Open(); err != nil {
			return errf("TTY_REQUIRED", "run it in a terminal, or use --password-stdin / PGADMIN_PASSWORD", "no terminal to read the pgAdmin password from")
		}
		defer t.Close()
	}
	if email == "" {
		if t == nil {
			return usageErr("auth", "pgAdmin email is required (--email or PGADMIN_EMAIL)")
		}
		if email, err = t.Prompt(ctx, "pgAdmin email: "); err != nil || email == "" {
			return usageErr("auth", "pgAdmin email is required")
		}
	}
	if pw == "" {
		if pw, err = t.Password(ctx, fmt.Sprintf("pgAdmin password for %s: ", email)); err != nil || pw == "" {
			return usageErr("auth", "password is required")
		}
	}
	return a.withLockedClient(ctx, u, func(c *pgadmin.Client) error {
		if err := c.Login(ctx, email, pw); err != nil {
			return err
		}
		_ = a.st.Remove("login_memo.json")
		a.rememberConn(u)
		a.cfg.Email = email
		if err := a.st.SaveConfig(a.cfg); err != nil {
			return errf("STATE", "", "save config: %v", err)
		}
		fmt.Fprintf(a.Stdout, "logged in to %s as %s\n", u, email)
		return nil
	})
}

// withLockedClient is used by auth commands, which must work without a valid session.
func (a *App) withLockedClient(ctx context.Context, u string, fn func(c *pgadmin.Client) error) error {
	unlock, err := a.st.Lock(a.timeout)
	if err != nil {
		return errf("SESSION_BUSY", "wait for the other pgadmin-cli command to finish", "%v", err)
	}
	defer unlock()
	c := pgadmin.New(&pgadmin.Session{URL: u}, a.clientOptions())
	err = fn(c)
	if err == nil {
		c.Changed = true
		a.saveSession(c)
	}
	return err
}

func authSetCookie(a *App, ctx context.Context, rest []string) error {
	u, err := a.baseURL()
	if err != nil {
		return err
	}
	var raw string
	switch {
	case len(rest) == 1 && rest[0] != "-":
		raw = rest[0]
	case len(rest) == 0 && !term.IsTerminal(int(os.Stdin.Fd())), len(rest) == 1:
		b, err := io.ReadAll(io.LimitReader(a.Stdin, 64<<10))
		if err != nil {
			return usageErr("auth", "read cookie from stdin: %v", err)
		}
		raw = string(b)
	default:
		return usageErr("auth", "usage: pgadmin-cli auth set-cookie '<pga4_session value or Cookie header>' (or pipe it via stdin)")
	}
	cookies := parseCookieInput(raw)
	if len(cookies) == 0 {
		return usageErr("auth", "no cookie found in input")
	}
	return a.withLockedClient(ctx, u, func(c *pgadmin.Client) error {
		c.S.Cookies = cookies
		c.S.UserAgent = firstNonEmpty(a.p.str("user-agent"), os.Getenv("PGADMIN_USER_AGENT"))
		uaHint := func(err error) error {
			e := fromPgAdmin(err)
			if c.S.UserAgent == "" && (e.Code == "AUTH_EXPIRED" || e.Code == "NOT_LOGGED_IN") {
				e.Hint = "pgAdmin binds sessions to the browser's User-Agent and may have invalidated this one: log in again in the browser, then retry with --user-agent '<navigator.userAgent from the DevTools console>'"
			}
			return e
		}
		if err := c.RefreshCSRF(ctx); err != nil {
			return uaHint(err)
		}
		email, err := c.CurrentUser(ctx)
		if err != nil {
			return uaHint(err)
		}
		c.S.Email = email
		a.rememberConn(u)
		if email != "" {
			a.cfg.Email = email
		}
		if err := a.st.SaveConfig(a.cfg); err != nil {
			return errf("STATE", "", "save config: %v", err)
		}
		fmt.Fprintf(a.Stdout, "session cookie accepted: %s as %s\n", u, firstNonEmpty(email, "(unknown user)"))
		return nil
	})
}

// parseCookieInput accepts a bare pga4_session value, "name=value", or a full Cookie header.
func parseCookieInput(raw string) map[string]string {
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(strings.ToLower(raw), "cookie:") {
		raw = strings.TrimSpace(raw[len("cookie:"):])
	}
	if raw == "" {
		return nil
	}
	out := map[string]string{}
	for _, part := range strings.Split(raw, ";") {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) == 2 && kv[0] != "" {
			out[kv[0]] = kv[1]
		}
	}
	if _, ok := out["pga4_session"]; !ok && !strings.Contains(raw, ";") {
		// A bare session value (which may itself contain '=').
		return map[string]string{"pga4_session": raw}
	}
	return out
}

func authStatus(a *App, ctx context.Context) error {
	u, err := a.baseURL()
	if err != nil {
		return err
	}
	fmt.Fprintf(a.Stdout, "url:        %s\n", u)
	var user string
	err = a.withPgAdmin(ctx, func(c *pgadmin.Client) error {
		var e error
		user, e = c.CurrentUser(ctx)
		return e
	})
	if err != nil {
		fmt.Fprintf(a.Stdout, "logged in:  no\n")
		return err
	}
	fmt.Fprintf(a.Stdout, "logged in:  yes (%s)\n", user)
	fmt.Fprintf(a.Stdout, "default db: %s\n", firstNonEmpty(os.Getenv("PGADMIN_DB"), a.cfg.DefaultDB, "(none; use `pgadmin-cli use Server/db`)"))
	g, gerr := a.st.LoadGuard()
	if gerr == nil {
		if g.Initialized() {
			fmt.Fprintf(a.Stdout, "write guard: enabled\n")
		} else {
			fmt.Fprintf(a.Stdout, "write guard: not initialized (exec is disabled until a human runs `pgadmin-cli guard init`)\n")
		}
	}
	return nil
}

func authLogout(a *App, ctx context.Context) error {
	u, err := a.baseURL()
	if err != nil {
		return err
	}
	if c, err := a.newClient(); err == nil && len(c.S.Cookies) > 0 {
		c.Logout(ctx)
	}
	_ = a.st.Remove("session.json")
	fmt.Fprintf(a.Stdout, "logged out of %s\n", u)
	return nil
}

// ---------- dbs / use ----------

func cmdDbs(a *App, ctx context.Context) error {
	if len(a.p.args) > 1 {
		return usageErr("dbs", "too many arguments")
	}
	cols := []output.Column{{Name: "server"}, {Name: "database"}, {Name: "status"}, {Name: "target"}}
	var rows [][]any
	err := a.withPgAdmin(ctx, func(c *pgadmin.Client) error {
		servers, err := c.Servers(ctx)
		if err != nil {
			return err
		}
		if len(a.p.args) == 1 {
			s, err := findServer(servers, a.p.args[0])
			if err != nil {
				return err
			}
			if err := a.connectServer(ctx, c, &s, false); err != nil {
				return err
			}
			servers = []pgadmin.Server{s}
		}
		for _, s := range servers {
			if !s.Connected {
				if err := a.tryConnectServer(ctx, c, &s); err != nil {
					if e := fromPgAdmin(err); e.Code == "AUTH_EXPIRED" || e.Code == "NOT_LOGGED_IN" {
						return err
					}
					rows = append(rows, []any{s.Name, nil, "server not connected (run `pgadmin-cli dbs '" + s.Name + "'` or set " + serverEnvName(s.Name) + ")", nil})
					continue
				}
			}
			dbs, err := c.Databases(ctx, s)
			if err != nil {
				return err
			}
			for _, d := range dbs {
				st := "available"
				if d.Connected {
					st = "connected"
				}
				rows = append(rows, []any{s.Name, d.Name, st, s.Name + "/" + d.Name})
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return output.Rows(a.Stdout, a.format(), cols, rows)
}

func cmdUse(a *App, ctx context.Context) error {
	if a.p.has("clear") {
		a.cfg.DefaultDB = ""
		if err := a.st.SaveConfig(a.cfg); err != nil {
			return errf("STATE", "", "%v", err)
		}
		fmt.Fprintln(a.Stdout, "default database cleared")
		return nil
	}
	if len(a.p.args) == 0 {
		if a.cfg.DefaultDB == "" {
			return errf("USAGE", "pgadmin-cli use 'Server/db'", "no default database set")
		}
		fmt.Fprintln(a.Stdout, a.cfg.DefaultDB)
		return nil
	}
	if len(a.p.args) != 1 {
		return usageErr("use", "expected exactly one argument: 'Server/db'")
	}
	return a.withPgAdmin(ctx, func(c *pgadmin.Client) error {
		t, err := a.resolve(ctx, c, a.p.args[0])
		if err != nil {
			return err
		}
		a.cfg.DefaultDB = t.Label
		if err := a.st.SaveConfig(a.cfg); err != nil {
			return errf("STATE", "", "%v", err)
		}
		fmt.Fprintf(a.Stdout, "default database: %s\n", t.Label)
		return nil
	})
}

// ---------- tables / describe ----------

func likePattern(p string) string {
	return strings.NewReplacer("*", "%", "?", "_").Replace(p)
}

func cmdTables(a *App, ctx context.Context) error {
	if len(a.p.args) > 1 {
		return usageErr("tables", "at most one name pattern is allowed")
	}
	limit, err := a.p.intVal("tables", "limit", 1000, 1, 10000)
	if err != nil {
		return err
	}
	where := ""
	schema := a.p.str("schema")
	if len(a.p.args) == 1 {
		pat := a.p.args[0]
		if i := strings.LastIndex(pat, "."); i >= 0 && schema == "" {
			schema, pat = pat[:i], pat[i+1:]
		}
		if pat != "" {
			where += " AND c.relname ILIKE " + sqlguard.QuoteLiteral(likePattern(pat))
		}
	}
	if schema != "" {
		where += " AND n.nspname ILIKE " + sqlguard.QuoteLiteral(likePattern(schema))
	}
	sql := `SELECT n.nspname AS schema, c.relname AS name,
  CASE c.relkind WHEN 'r' THEN 'table' WHEN 'p' THEN 'partitioned table' WHEN 'v' THEN 'view'
    WHEN 'm' THEN 'materialized view' WHEN 'f' THEN 'foreign table' END AS type,
  CASE WHEN c.reltuples < 0 THEN NULL ELSE c.reltuples::bigint END AS est_rows,
  CASE WHEN c.relkind IN ('r','p','m') THEN pg_size_pretty(pg_total_relation_size(c.oid)) END AS size,
  obj_description(c.oid, 'pg_class') AS comment
FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
WHERE c.relkind IN ('r','p','v','m','f') AND NOT c.relispartition
  AND n.nspname NOT IN ('pg_catalog','information_schema') AND n.nspname NOT LIKE 'pg\_toast%' AND n.nspname NOT LIKE 'pg\_temp\_%'` +
		where + fmt.Sprintf("\nORDER BY 1, 2 LIMIT %d", limit+1)
	return a.withQT(ctx, func(c *pgadmin.Client, t *target, q *pgadmin.QueryTool) error {
		qc, cancel := a.qctx(ctx)
		defer cancel()
		if err := a.begin(qc, q, true); err != nil {
			return err
		}
		res, err := q.Run(qc, sql, limit+1)
		if err != nil {
			return err
		}
		return a.printRows(res, limit)
	})
}

func toOutCols(cs []pgadmin.Column) []output.Column {
	out := make([]output.Column, len(cs))
	for i, c := range cs {
		out[i] = output.Column{Name: c.Name, Type: c.Type}
	}
	return out
}

// printRows writes a result set and the truncation marker (stdout for tables, stderr otherwise).
func (a *App) printRows(res *pgadmin.Result, limit int) error {
	rows := res.Rows
	truncated := len(rows) > limit || res.Total > limit
	if len(rows) > limit {
		rows = rows[:limit]
	}
	if err := output.Rows(a.Stdout, a.format(), toOutCols(res.Columns), rows); err != nil {
		return err
	}
	if truncated {
		if a.format() == "table" {
			fmt.Fprintf(a.Stdout, "... truncated at %d rows\n", limit)
		} else {
			fmt.Fprintf(a.Stderr, "warning: truncated at %d rows (use --limit, max 10000, or narrow the query)\n", limit)
		}
	}
	if res.Messages != "" {
		for _, l := range strings.Split(strings.TrimSpace(res.Messages), "\n") {
			fmt.Fprintf(a.Stderr, "notice: %s\n", l)
		}
	}
	return nil
}

type describeSection struct {
	Title string
	SQL   string
	Res   *pgadmin.Result
}

func cmdDescribe(a *App, ctx context.Context) error {
	if len(a.p.args) != 1 {
		return usageErr("describe", "expected exactly one table name, e.g. public.orders")
	}
	name, err := sqlguard.ParseTableArg(a.p.args[0])
	if err != nil {
		return usageErr("describe", "invalid table name %q", a.p.args[0])
	}
	rel := "to_regclass(" + sqlguard.QualifiedLiteral(name) + ")"
	secs := []*describeSection{
		{Title: "columns", SQL: `SELECT a.attname AS column, pg_catalog.format_type(a.atttypid, a.atttypmod) AS type,
  NOT a.attnotnull AS nullable, pg_catalog.pg_get_expr(d.adbin, d.adrelid) AS default,
  pg_catalog.col_description(a.attrelid, a.attnum) AS comment
FROM pg_catalog.pg_attribute a LEFT JOIN pg_catalog.pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
WHERE a.attrelid = ` + rel + ` AND a.attnum > 0 AND NOT a.attisdropped ORDER BY a.attnum`},
		{Title: "constraints", SQL: `SELECT conname AS name, CASE contype WHEN 'p' THEN 'primary key' WHEN 'u' THEN 'unique'
  WHEN 'f' THEN 'foreign key' WHEN 'c' THEN 'check' WHEN 'x' THEN 'exclusion' ELSE contype::text END AS type,
  pg_catalog.pg_get_constraintdef(oid, true) AS definition
FROM pg_catalog.pg_constraint WHERE conrelid = ` + rel + ` ORDER BY contype <> 'p', contype, conname`},
		{Title: "indexes", SQL: `SELECT i.indexrelid::regclass::text AS name, pg_catalog.pg_get_indexdef(i.indexrelid) AS definition
FROM pg_catalog.pg_index i WHERE i.indrelid = ` + rel + ` ORDER BY i.indisprimary DESC, 1`},
		{Title: "referenced by", SQL: `SELECT conrelid::regclass::text AS "table", conname AS name, pg_catalog.pg_get_constraintdef(oid, true) AS definition
FROM pg_catalog.pg_constraint WHERE confrelid = ` + rel + ` AND contype = 'f' ORDER BY 1, 2`},
		{Title: "triggers", SQL: `SELECT tgname AS name, CASE tgenabled WHEN 'D' THEN 'disabled' ELSE 'enabled' END AS status,
  pg_catalog.pg_get_triggerdef(oid, true) AS definition
FROM pg_catalog.pg_trigger WHERE tgrelid = ` + rel + ` AND NOT tgisinternal ORDER BY 1`},
	}
	return a.withQT(ctx, func(c *pgadmin.Client, t *target, q *pgadmin.QueryTool) error {
		qc, cancel := a.qctx(ctx)
		defer cancel()
		if err := a.begin(qc, q, true); err != nil {
			return err
		}
		info, err := q.Run(qc, `SELECT c.oid::regclass::text AS name,
  CASE c.relkind WHEN 'r' THEN 'table' WHEN 'p' THEN 'partitioned table' WHEN 'v' THEN 'view'
    WHEN 'm' THEN 'materialized view' WHEN 'f' THEN 'foreign table' WHEN 'S' THEN 'sequence' WHEN 'i' THEN 'index' ELSE c.relkind::text END AS type,
  CASE WHEN c.reltuples < 0 THEN NULL ELSE c.reltuples::bigint END AS est_rows,
  pg_catalog.obj_description(c.oid, 'pg_class') AS comment,
  CASE WHEN c.relkind IN ('v','m') THEN pg_catalog.pg_get_viewdef(c.oid, true) END AS view_definition
FROM pg_catalog.pg_class c WHERE c.oid = `+rel, 1)
		if err != nil {
			return err
		}
		if len(info.Rows) == 0 {
			return errf("NOT_FOUND", "list tables with `pgadmin-cli tables`; quote mixed-case names: '\"MyTable\"'", "relation %s does not exist in %s (or is not on the search_path)", name, t.Label)
		}
		for _, s := range secs {
			if s.Res, err = q.Run(qc, s.SQL, 10000); err != nil {
				return err
			}
		}
		return a.printDescribe(info, secs)
	})
}

func (a *App) printDescribe(info *pgadmin.Result, secs []*describeSection) error {
	r := info.Rows[0]
	switch a.format() {
	case "csv":
		return output.CSV(a.Stdout, toOutCols(secs[0].Res.Columns), secs[0].Res.Rows)
	case "json":
		var b strings.Builder
		b.WriteString(strings.TrimSuffix(string(output.JSONObject(toOutCols(info.Columns), r)), "}"))
		for _, s := range secs {
			var rows strings.Builder
			if err := output.JSONRows(&rows, toOutCols(s.Res.Columns), s.Res.Rows); err != nil {
				return err
			}
			key, _ := json.Marshal(strings.ReplaceAll(s.Title, " ", "_"))
			fmt.Fprintf(&b, ",%s:%s", key, strings.TrimSpace(rows.String()))
		}
		b.WriteString("}")
		var buf bytes.Buffer
		if err := json.Indent(&buf, []byte(b.String()), "", "  "); err != nil {
			return err
		}
		buf.WriteByte('\n')
		_, err := a.Stdout.Write(buf.Bytes())
		return err
	}
	text := func(v any) string {
		s, ok := output.Text(v)
		if !ok {
			return ""
		}
		return s
	}
	fmt.Fprintf(a.Stdout, "# %s (%s", text(r[0]), text(r[1]))
	if est := text(r[2]); est != "" {
		fmt.Fprintf(a.Stdout, ", ~%s rows", est)
	}
	fmt.Fprint(a.Stdout, ")")
	if cm := text(r[3]); cm != "" {
		fmt.Fprintf(a.Stdout, " - %s", strings.ReplaceAll(cm, "\n", " "))
	}
	fmt.Fprintln(a.Stdout)
	for i, s := range secs {
		if i > 0 && len(s.Res.Rows) == 0 {
			continue
		}
		if i > 0 {
			fmt.Fprintf(a.Stdout, "\n# %s\n", s.Title)
		}
		if err := output.TableRows(a.Stdout, toOutCols(s.Res.Columns), s.Res.Rows); err != nil {
			return err
		}
	}
	if vd := text(r[4]); vd != "" {
		fmt.Fprintf(a.Stdout, "\n# view definition\n%s\n", strings.TrimSpace(vd))
	}
	return nil
}

// ---------- query ----------

// readSQL takes SQL from exactly one source: positional argument, --file F, or stdin (--file - or piped).
func (a *App) readSQL() (string, error) {
	file := a.p.str("file")
	n := 0
	if len(a.p.args) > 0 {
		n++
	}
	if a.p.has("file") {
		n++
	}
	if n > 1 {
		return "", usageErr(a.cmd, "give the SQL either as an argument or with --file, not both")
	}
	if len(a.p.args) > 1 {
		return "", usageErr(a.cmd, "SQL must be a single (quoted) argument; got %d arguments", len(a.p.args))
	}
	var sql string
	switch {
	case len(a.p.args) == 1 && a.p.args[0] != "-":
		sql = a.p.args[0]
	case file != "" && file != "-":
		b, err := os.ReadFile(file)
		if err != nil {
			return "", usageErr(a.cmd, "read --file: %v", err)
		}
		sql = string(b)
	default:
		if f, ok := a.Stdin.(*os.File); ok && term.IsTerminal(int(f.Fd())) && !(len(a.p.args) == 1 || file == "-") {
			return "", usageErr(a.cmd, "no SQL given: pass it as an argument, with --file F, or on stdin")
		}
		b, err := io.ReadAll(bufio.NewReader(io.LimitReader(a.Stdin, 16<<20)))
		if err != nil {
			return "", usageErr(a.cmd, "read SQL from stdin: %v", err)
		}
		sql = string(b)
	}
	if strings.TrimSpace(sql) == "" {
		return "", errf(sqlguard.CodeEmpty, "pass the SQL as an argument, with --file F, or on stdin", "no SQL given")
	}
	return sql, nil
}

func analyzeErr(an *sqlguard.Analysis) *CLIError {
	e := &CLIError{Code: an.Code, Msg: an.Reason}
	switch an.Code {
	case sqlguard.CodeSyntax:
		e.Hint = "fix the SQL syntax (PostgreSQL dialect)"
	case sqlguard.CodeMulti:
		e.Hint = "send one statement per call"
	case sqlguard.CodeNoWhere:
		e.Hint = "add a WHERE clause that selects the rows to change"
	case sqlguard.CodeForbidden, sqlguard.CodeDangerFunc:
		e.Hint = "this statement is blocked by pgadmin-cli policy; ask a human to run it in pgAdmin if it is really needed"
	}
	return e
}

func cmdQuery(a *App, ctx context.Context) error {
	limit, err := a.p.intVal("query", "limit", 100, 1, 10000)
	if err != nil {
		return err
	}
	sql, err := a.readSQL()
	if err != nil {
		return err
	}
	an, err := sqlguard.Analyze(sql)
	if err != nil {
		return err
	}
	if an.Code != "" {
		return analyzeErr(an)
	}
	if an.Class != sqlguard.ClassRead {
		return errf("READ_ONLY_VIOLATION", "use `pgadmin-cli exec` for writes (preview + human approval)", "%s is not a read-only statement", an.Kind)
	}
	run := an.WithLimit(limit + 1)
	return a.withQT(ctx, func(c *pgadmin.Client, t *target, q *pgadmin.QueryTool) error {
		qc, cancel := a.qctx(ctx)
		defer cancel()
		if err := a.checkServerSupports(qc, q, an); err != nil {
			return err
		}
		if err := a.begin(qc, q, true); err != nil {
			return err
		}
		res, err := q.Run(qc, run, limit+1)
		if err != nil {
			return err
		}
		if res.Columns == nil {
			fmt.Fprintln(a.Stdout, res.Tag)
			return nil
		}
		return a.printRows(res, limit)
	})
}
