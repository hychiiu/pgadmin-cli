// Package app implements the pgadmin-cli commands.
package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"pgadmin-cli/internal/pgadmin"
	"pgadmin-cli/internal/sqlguard"
	"pgadmin-cli/internal/state"
	"pgadmin-cli/internal/tty"
)

var Version = "dev"

type command struct {
	name  string
	flags []flagSpec
	run   func(a *App, ctx context.Context) error
}

type App struct {
	Stdin          io.Reader
	Stdout, Stderr io.Writer

	cmd     string
	p       *parsed
	st      *state.Store
	cfg     *state.Config
	timeout time.Duration
}

var dbFlag = flagSpec{Name: "db", Short: "d", Kind: strFlag}
var formatFlag = flagSpec{Name: "format", Short: "f", Kind: strFlag}

func commands() map[string]command {
	return map[string]command{
		"auth":     {name: "auth", flags: []flagSpec{{Name: "email", Kind: strFlag}, {Name: "password-stdin", Kind: boolFlag}, {Name: "user-agent", Kind: strFlag}}, run: cmdAuth},
		"dbs":      {name: "dbs", flags: []flagSpec{formatFlag}, run: cmdDbs},
		"use":      {name: "use", flags: []flagSpec{{Name: "clear", Kind: boolFlag}}, run: cmdUse},
		"tables":   {name: "tables", flags: []flagSpec{dbFlag, formatFlag, {Name: "schema", Short: "s", Kind: strFlag}, {Name: "limit", Kind: strFlag}}, run: cmdTables},
		"describe": {name: "describe", flags: []flagSpec{dbFlag, formatFlag}, run: cmdDescribe},
		"query":    {name: "query", flags: []flagSpec{dbFlag, formatFlag, {Name: "file", Kind: strFlag}, {Name: "limit", Kind: strFlag}}, run: cmdQuery},
		"exec": {name: "exec", flags: []flagSpec{dbFlag, formatFlag, {Name: "file", Kind: strFlag}, {Name: "dry-run", Kind: boolFlag},
			{Name: "max-rows", Kind: strFlag}, {Name: "preview-rows", Kind: strFlag}}, run: cmdExec},
		"approve": {name: "approve", flags: []flagSpec{}, run: cmdApprove},
		"plans":   {name: "plans", flags: []flagSpec{formatFlag}, run: cmdPlans},
		"guard":   {name: "guard", flags: []flagSpec{}, run: cmdGuard},
		"lock":    {name: "lock", flags: []flagSpec{dbFlag}, run: cmdLock},
		"unlock":  {name: "unlock", flags: []flagSpec{dbFlag}, run: cmdUnlock},
		"version": {name: "version", run: func(a *App, _ context.Context) error { fmt.Fprintln(a.Stdout, "pgadmin-cli "+Version); return nil }},
	}
}

// Main runs the CLI and returns the process exit code.
func Main(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	a := &App{Stdin: stdin, Stdout: stdout, Stderr: stderr}
	if err := a.run(args); err != nil {
		ce := fromPgAdmin(err)
		printErr(stderr, ce)
		return ce.Exit()
	}
	return ExitOK
}

func (a *App) run(args []string) error {
	if len(args) == 0 {
		fmt.Fprint(a.Stdout, helpText(""))
		return nil
	}
	name := args[0]
	switch name {
	case "help", "-h", "--help":
		topic := ""
		if len(args) > 1 {
			topic = args[1]
		}
		t := helpText(topic)
		if t == "" {
			return usageErr("", "no help topic %q", topic)
		}
		fmt.Fprint(a.Stdout, t)
		return nil
	case "--version", "-v":
		name = "version"
	}
	cmd, ok := commands()[name]
	if !ok {
		return usageErr("", "unknown command %q", name)
	}
	p, err := parseArgs(name, args[1:], cmd.flags)
	if err != nil {
		return err
	}
	if p.has("help") {
		fmt.Fprint(a.Stdout, helpText(name))
		return nil
	}
	a.cmd, a.p = name, p
	a.timeout = 30 * time.Second
	if v := p.str("timeout"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < time.Second || d > time.Hour {
			return usageErr(name, "--timeout must be a duration between 1s and 1h, e.g. 30s or 5m")
		}
		a.timeout = d
	}
	if f := p.str("format"); f != "" && f != "table" && f != "json" && f != "csv" {
		return usageErr(name, "--format must be table, json or csv")
	}
	if name != "version" {
		st, err := state.Open()
		if err != nil {
			return errf("STATE", "check permissions of the state directory or set PGADMIN_CLI_HOME", "%v", err)
		}
		a.st = st
		if a.cfg, err = st.LoadConfig(); err != nil {
			return errf("STATE", "fix or delete the file", "%v", err)
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err = cmd.run(a, ctx)
	var ce *CLIError
	if errors.As(err, &ce) && ce.Code == "COMMIT_UNKNOWN" {
		return err // never relabel an uncertain commit as "rolled back"
	}
	if err != nil && ctx.Err() != nil {
		return errf("INTERRUPTED", "the open transaction (if any) was rolled back", "interrupted")
	}
	return err
}

func (a *App) format() string {
	if f := a.p.str("format"); f != "" {
		return f
	}
	return "table"
}

func envBool(name string) bool {
	v := strings.ToLower(os.Getenv(name))
	return v == "1" || v == "true" || v == "yes"
}

func (a *App) baseURL() (string, error) {
	u := a.p.str("url")
	if u == "" {
		u = os.Getenv("PGADMIN_URL")
	}
	if u == "" {
		u = a.cfg.URL
	}
	if u == "" {
		return "", errf("CONFIG", "pass --url https://pgadmin.example.com or set PGADMIN_URL (saved by `auth login`)", "pgAdmin URL is not configured")
	}
	n, err := pgadmin.NormalizeURL(u)
	if err != nil {
		return "", errf("CONFIG", "use a URL like https://pgadmin.example.com", "%v", err)
	}
	return n, nil
}

func (a *App) clientOptions() pgadmin.Options {
	return pgadmin.Options{
		Insecure: a.p.has("insecure") || a.cfg.Insecure || envBool("PGADMIN_INSECURE"),
		NoProxy:  a.p.has("no-proxy") || a.cfg.NoProxy || envBool("PGADMIN_NO_PROXY"),
		Timeout:  a.timeout + 30*time.Second,
	}
}

type loginMemo struct {
	FailedHash string    `json:"failed_hash,omitempty"`
	FailedAt   time.Time `json:"failed_at,omitempty"`
}

func credHash(url, email, pw string) string {
	h := sha256.Sum256([]byte(url + "\x00" + email + "\x00" + pw))
	return hex.EncodeToString(h[:])
}

// newClient builds a client from the stored session for the configured URL.
func (a *App) newClient() (*pgadmin.Client, error) {
	u, err := a.baseURL()
	if err != nil {
		return nil, err
	}
	var s pgadmin.Session
	if err := a.st.ReadJSON("session.json", &s); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, errf("STATE", "run `pgadmin-cli auth login`", "%v", err)
	}
	if s.URL != u {
		s = pgadmin.Session{URL: u}
	}
	return pgadmin.New(&s, a.clientOptions()), nil
}

func (a *App) saveSession(c *pgadmin.Client) {
	if c.Changed {
		c.S.UpdatedAt = time.Now()
		_ = a.st.WriteJSON("session.json", c.S)
		c.Changed = false
	}
}

// tryAutoLogin logs in with PGADMIN_EMAIL/PGADMIN_PASSWORD at most once per
// credential set: after a failure the same credentials are never retried, so an
// agent loop cannot lock the pgAdmin account.
func (a *App) tryAutoLogin(ctx context.Context, c *pgadmin.Client) (bool, error) {
	email, pw := os.Getenv("PGADMIN_EMAIL"), os.Getenv("PGADMIN_PASSWORD")
	if email == "" || pw == "" {
		return false, nil
	}
	h := credHash(c.S.URL, email, pw)
	var memo loginMemo
	_ = a.st.ReadJSON("login_memo.json", &memo)
	if memo.FailedHash == h {
		return false, errf("LOGIN_SKIPPED", "fix PGADMIN_EMAIL/PGADMIN_PASSWORD, or run `pgadmin-cli auth login` (clears this block)",
			"automatic re-login skipped: these credentials already failed at %s", memo.FailedAt.Format(time.RFC3339))
	}
	if err := c.Login(ctx, email, pw); err != nil {
		var pe *pgadmin.Error
		if errors.As(err, &pe) && pe.Kind == pgadmin.ErrLoginFailed {
			_ = a.st.WriteJSON("login_memo.json", loginMemo{FailedHash: h, FailedAt: time.Now()})
		}
		return false, err
	}
	_ = a.st.Remove("login_memo.json")
	a.saveSession(c)
	return true, nil
}

func isAuthErr(err error) bool {
	var pe *pgadmin.Error
	return errors.As(err, &pe) && pe.Kind == pgadmin.ErrAuth
}

// withPgAdmin runs fn with a logged-in client while holding the cross-process lock.
func (a *App) withPgAdmin(ctx context.Context, fn func(c *pgadmin.Client) error) error {
	unlock, err := a.st.Lock(a.timeout + 30*time.Second)
	if err != nil {
		return errf("SESSION_BUSY", "wait for the other pgadmin-cli command to finish", "%v", err)
	}
	defer unlock()
	c, err := a.newClient()
	if err != nil {
		return err
	}
	defer a.saveSession(c)
	if len(c.S.Cookies) == 0 {
		ok, lerr := a.tryAutoLogin(ctx, c)
		if lerr != nil {
			return lerr
		}
		if !ok {
			return errf("NOT_LOGGED_IN", "run `pgadmin-cli auth login --url <pgadmin-url>` (or set PGADMIN_EMAIL/PGADMIN_PASSWORD)", "not logged in to pgAdmin")
		}
	}
	err = fn(c)
	if err != nil && isAuthErr(err) {
		ok, lerr := a.tryAutoLogin(ctx, c)
		if lerr != nil {
			return lerr
		}
		if ok {
			err = fn(c)
		}
	}
	return err
}

type target struct {
	srv   pgadmin.Server
	db    pgadmin.Database
	Label string
}

func (a *App) targetSpec() string {
	if v := a.p.str("db"); v != "" {
		return v
	}
	if v := os.Getenv("PGADMIN_DB"); v != "" {
		return v
	}
	return a.cfg.DefaultDB
}

func splitTarget(spec string) (string, string) {
	if i := strings.LastIndex(spec, "/"); i >= 0 {
		return spec[:i], spec[i+1:]
	}
	return spec, ""
}

func findServer(servers []pgadmin.Server, name string) (pgadmin.Server, error) {
	var ci []pgadmin.Server
	for _, s := range servers {
		if s.Name == name || s.Group+"/"+s.Name == name {
			return s, nil
		}
		if strings.EqualFold(s.Name, name) {
			ci = append(ci, s)
		}
	}
	if len(ci) == 1 {
		return ci[0], nil
	}
	names := make([]string, 0, len(servers))
	for _, s := range servers {
		names = append(names, s.Name)
	}
	sort.Strings(names)
	return pgadmin.Server{}, errf("NOT_FOUND", "available servers: "+strings.Join(names, ", ")+" (see `pgadmin-cli dbs`)", "no pgAdmin server named %q", name)
}

func serverEnvName(s string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(s) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return "PGADMIN_DB_PASSWORD_" + b.String()
}

// connectServer makes sure pgAdmin holds a connection to srv, asking for the
// database password (env, then terminal) only when pgAdmin needs one.
func (a *App) connectServer(ctx context.Context, c *pgadmin.Client, srv *pgadmin.Server, force bool) error {
	if srv.Connected && !force {
		return nil
	}
	err := c.ConnectServer(ctx, *srv, "")
	var pe *pgadmin.Error
	if err != nil && errors.As(err, &pe) && pe.Kind == pgadmin.ErrNeedPassword {
		pw := os.Getenv(serverEnvName(srv.Name))
		if pw == "" {
			pw = os.Getenv("PGADMIN_DB_PASSWORD")
		}
		if pw == "" {
			t, terr := tty.Open()
			if terr != nil {
				return &CLIError{Code: "DB_PASSWORD_REQUIRED", Msg: pe.Msg,
					Hint: fmt.Sprintf("set %s or PGADMIN_DB_PASSWORD, or run any command for this server once in a terminal; pgAdmin then keeps the connection for this login session", serverEnvName(srv.Name))}
			}
			pw, terr = t.Password(ctx, fmt.Sprintf("Database password for %s on server %q: ", firstNonEmpty(srv.User, "user"), srv.Name))
			t.Close()
			if terr != nil {
				return errf("DB_PASSWORD_REQUIRED", "", "reading password: %v", terr)
			}
		}
		err = c.ConnectServer(ctx, *srv, pw)
	}
	if err != nil {
		return err
	}
	srv.Connected = true
	return nil
}

// tryConnectServer connects srv without ever prompting: it uses an env password if one is
// set, otherwise only succeeds when pgAdmin needs no password (saved password, trust auth).
func (a *App) tryConnectServer(ctx context.Context, c *pgadmin.Client, srv *pgadmin.Server) error {
	pw := firstNonEmpty(os.Getenv(serverEnvName(srv.Name)), os.Getenv("PGADMIN_DB_PASSWORD"))
	if err := c.ConnectServer(ctx, *srv, pw); err != nil {
		return err
	}
	srv.Connected = true
	return nil
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

// resolve finds server+database for spec (Server/db; bare Server = maintenance DB) and connects.
func (a *App) resolve(ctx context.Context, c *pgadmin.Client, spec string) (*target, error) {
	if spec == "" {
		return nil, errf("USAGE", "pass -d 'Server/db' or set a default with `pgadmin-cli use 'Server/db'` (list them with `pgadmin-cli dbs`)", "no database selected")
	}
	servers, err := c.Servers(ctx)
	if err != nil {
		return nil, err
	}
	sname, dname := splitTarget(spec)
	srv, err := findServer(servers, sname)
	if err != nil && dname != "" {
		// Server names may themselves contain "/": try the whole spec as a server name.
		if s2, err2 := findServer(servers, spec); err2 == nil {
			srv, err, dname = s2, nil, ""
		}
	}
	if err != nil {
		return nil, err
	}
	if err := a.connectServer(ctx, c, &srv, false); err != nil {
		return nil, err
	}
	if dname == "" {
		dname = srv.MaintDB
	}
	dbs, err := c.Databases(ctx, srv)
	if err != nil {
		return nil, err
	}
	for _, d := range dbs {
		if d.Name == dname {
			return &target{srv: srv, db: d, Label: srv.Name + "/" + d.Name}, nil
		}
	}
	names := make([]string, 0, len(dbs))
	for _, d := range dbs {
		names = append(names, d.Name)
	}
	return nil, errf("NOT_FOUND", "databases on "+srv.Name+": "+strings.Join(names, ", "), "database %q not found on server %q", dname, srv.Name)
}

// openQT opens a Query Tool transaction, re-connecting the server once if pgAdmin asks for a password.
func (a *App) openQT(ctx context.Context, c *pgadmin.Client, t *target) (*pgadmin.QueryTool, error) {
	q, err := c.OpenQueryTool(ctx, t.srv, t.db)
	var pe *pgadmin.Error
	if err != nil && errors.As(err, &pe) && pe.Kind == pgadmin.ErrNeedPassword {
		if cerr := a.connectServer(ctx, c, &t.srv, true); cerr != nil {
			return nil, cerr
		}
		q, err = c.OpenQueryTool(ctx, t.srv, t.db)
	}
	return q, err
}

// withQT resolves the target and runs fn inside a Query Tool session that is always
// rolled back and closed afterwards (also on errors and Ctrl-C).
func (a *App) withQT(ctx context.Context, fn func(c *pgadmin.Client, t *target, q *pgadmin.QueryTool) error) error {
	return a.withPgAdmin(ctx, func(c *pgadmin.Client) error {
		t, err := a.resolve(ctx, c, a.targetSpec())
		if err != nil {
			return err
		}
		q, err := a.openQT(ctx, c, t)
		if err != nil {
			return err
		}
		defer func() {
			bg, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_, _ = q.Run(bg, "ROLLBACK", 0)
			q.Close()
		}()
		return fn(c, t, q)
	})
}

// txSettings also pins standard_conforming_strings: sqlguard parses with the
// PostgreSQL default (on), and a server configured with it off would split a
// statement like '\' ; ... differently, letting hidden statements through.
func (a *App) txSettings() string {
	return fmt.Sprintf("SET LOCAL standard_conforming_strings = on; SET LOCAL statement_timeout = %d; SET LOCAL lock_timeout = '5s'; SET LOCAL idle_in_transaction_session_timeout = %d",
		a.timeout.Milliseconds(), (a.timeout + 5*time.Minute).Milliseconds())
}

func (a *App) begin(ctx context.Context, q *pgadmin.QueryTool, readOnly bool) error {
	b := "BEGIN"
	if readOnly {
		b = "BEGIN READ ONLY"
	}
	_, err := q.Run(ctx, b+"; "+a.txSettings(), 0)
	return err
}

// checkServerSupports refuses statements that use syntax newer than the server
// (sqlguard parses with the PostgreSQL 17 grammar). The version is only queried
// when the statement actually needs more than the oldest supported server.
func (a *App) checkServerSupports(ctx context.Context, q *pgadmin.QueryTool, an *sqlguard.Analysis) error {
	if an.MinServer == 0 {
		return nil
	}
	res, err := q.Run(ctx, "SELECT current_setting('server_version_num'), current_setting('server_version')", 1)
	if err != nil {
		return err
	}
	if len(res.Rows) == 0 || len(res.Rows[0]) < 2 {
		return errf("PGADMIN_PROTOCOL", "", "could not read the server version")
	}
	num, err := strconv.Atoi(cellStr(res.Rows[0][0]))
	if err != nil {
		return errf("PGADMIN_PROTOCOL", "", "unexpected server_version_num %q", cellStr(res.Rows[0][0]))
	}
	if num >= an.MinServer {
		return nil
	}
	hint := "rewrite the statement with syntax supported by PostgreSQL " + sqlguard.VersionString(num/10000*10000)
	if strings.HasPrefix(an.MinFeature, "MERGE") {
		hint = "rewrite it as INSERT ... ON CONFLICT, UPDATE ... FROM or DELETE ... USING (one statement per call)"
	}
	return errf("UNSUPPORTED_SYNTAX", hint, "%s requires PostgreSQL %s or later; the server runs %s",
		an.MinFeature, sqlguard.VersionString(an.MinServer), cellStr(res.Rows[0][1]))
}

func (a *App) qctx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, a.timeout+20*time.Second)
}
