// Package pgadmin talks to the pgAdmin 4 (8.x) web API the same way the browser UI does.
package pgadmin

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
)

var debug = os.Getenv("PGADMIN_CLI_DEBUG") == "1"

type ErrKind int

const (
	ErrAuth ErrKind = iota + 1
	ErrLoginFailed
	ErrNetwork
	ErrProtocol
	ErrNeedPassword
	ErrConnect
	ErrSQL
	ErrTimeout
	ErrTransLost
)

type Error struct {
	Kind     ErrKind
	Msg      string
	SQLState string
	Detail   string
}

func (e *Error) Error() string { return e.Msg }

func newErr(k ErrKind, format string, a ...any) *Error {
	return &Error{Kind: k, Msg: fmt.Sprintf(format, a...)}
}

// Session is the persisted login state.
type Session struct {
	URL     string            `json:"url"`
	Email   string            `json:"email,omitempty"`
	Cookies map[string]string `json:"cookies"`
	CSRF    string            `json:"csrf,omitempty"`
	// UserAgent is replayed on every request: pgAdmin binds sessions to the
	// client's User-Agent, so a browser cookie only works with the browser's UA.
	UserAgent string    `json:"user_agent,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

type Options struct {
	Insecure bool
	NoProxy  bool
	Timeout  time.Duration
}

type Client struct {
	S       *Session
	base    string
	hc      *http.Client
	Changed bool
}

func New(s *Session, o Options) *Client {
	if s.Cookies == nil {
		s.Cookies = map[string]string{}
	}
	tr := &http.Transport{Proxy: http.ProxyFromEnvironment, TLSClientConfig: &tls.Config{InsecureSkipVerify: o.Insecure}} //nolint:gosec // opt-in via --insecure
	if o.NoProxy {
		tr.Proxy = nil
	}
	if o.Timeout == 0 {
		o.Timeout = 30 * time.Second
	}
	return &Client{
		S:    s,
		base: strings.TrimRight(s.URL, "/"),
		hc: &http.Client{Transport: tr, Timeout: o.Timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
}

// NormalizeURL validates and normalises a pgAdmin base URL.
func NormalizeURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("pgAdmin URL is empty")
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", fmt.Errorf("invalid pgAdmin URL %q", raw)
	}
	u.RawQuery, u.Fragment = "", ""
	return strings.TrimRight(u.String(), "/"), nil
}

type rawResp struct {
	Status   int
	Body     []byte
	Location string
}

func (c *Client) send(ctx context.Context, method, path string, body io.Reader, ctype string, withCSRF bool) (*rawResp, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return nil, newErr(ErrProtocol, "build request: %v", err)
	}
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	ua := c.S.UserAgent
	if ua == "" {
		ua = "pgadmin-cli"
	}
	req.Header.Set("User-Agent", ua)
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	if withCSRF && c.S.CSRF != "" {
		req.Header.Set("X-pgA-CSRFToken", c.S.CSRF)
	}
	for k, v := range c.S.Cookies {
		req.AddCookie(&http.Cookie{Name: k, Value: v})
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, newErr(ErrTimeout, "request to pgAdmin cancelled: %v", ctx.Err())
		}
		return nil, newErr(ErrNetwork, "cannot reach pgAdmin at %s: %v", c.base, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 512<<20))
	if err != nil {
		return nil, newErr(ErrNetwork, "read pgAdmin response: %v", err)
	}
	if debug {
		snip := b
		if len(snip) > 300 {
			snip = snip[:300]
		}
		fmt.Fprintf(os.Stderr, "debug: %s %s -> %d %s\n", method, path, resp.StatusCode, bytes.ReplaceAll(snip, []byte("\n"), []byte(" ")))
	}
	for _, ck := range resp.Cookies() {
		if ck.MaxAge < 0 || (!ck.Expires.IsZero() && ck.Expires.Before(time.Now()) && ck.Expires.Unix() > 0) {
			if _, ok := c.S.Cookies[ck.Name]; ok {
				delete(c.S.Cookies, ck.Name)
				c.Changed = true
			}
			continue
		}
		if c.S.Cookies[ck.Name] != ck.Value {
			c.S.Cookies[ck.Name] = ck.Value
			c.Changed = true
		}
	}
	return &rawResp{Status: resp.StatusCode, Body: b, Location: resp.Header.Get("Location")}, nil
}

func isLoginRedirect(r *rawResp) bool {
	return (r.Status == 301 || r.Status == 302 || r.Status == 303) && strings.Contains(r.Location, "/login")
}

// api performs an authenticated API call. On a CSRF rejection it refreshes the token once.
func (c *Client) api(ctx context.Context, method, path string, payload any) (*rawResp, error) {
	for attempt := 0; ; attempt++ {
		var body io.Reader
		ctype := ""
		if payload != nil {
			b, _ := json.Marshal(payload)
			body, ctype = bytes.NewReader(b), "application/json"
		}
		r, err := c.send(ctx, method, path, body, ctype, true)
		if err != nil {
			return nil, err
		}
		// pgAdmin also answers 401 when a *database* password is missing or wrong;
		// that body carries prompt_password and must not be read as a lost login.
		if isLoginRedirect(r) || (r.Status == 401 && !bytes.Contains(r.Body, []byte(`"prompt_password"`))) {
			return nil, newErr(ErrAuth, "pgAdmin session is not logged in or has expired")
		}
		if r.Status == 400 && bytes.Contains(r.Body, []byte("CSRF")) {
			if bytes.Contains(r.Body, []byte("CSRF session token is missing")) {
				return nil, newErr(ErrAuth, "pgAdmin session has expired")
			}
			if attempt == 0 {
				if err := c.RefreshCSRF(ctx); err != nil {
					return nil, err
				}
				continue
			}
			return nil, newErr(ErrAuth, "pgAdmin rejected the CSRF token; log in again")
		}
		return r, nil
	}
}

var csrfRe = regexp.MustCompile(`pgAdmin\['csrf_token'\]\s*=\s*'([^']+)'`)

// RefreshCSRF fetches the API CSRF token; it also proves the session is valid.
func (c *Client) RefreshCSRF(ctx context.Context) error {
	r, err := c.send(ctx, "GET", "/browser/js/utils.js", nil, "", false)
	if err != nil {
		return err
	}
	if isLoginRedirect(r) || r.Status == 401 || r.Status == 302 {
		return newErr(ErrAuth, "pgAdmin session is not logged in or has expired")
	}
	if r.Status != 200 {
		return newErr(ErrProtocol, "unexpected HTTP %d from %s/browser/js/utils.js (is this a pgAdmin 4 URL?)", r.Status, c.base)
	}
	m := csrfRe.FindSubmatch(r.Body)
	if m == nil {
		return newErr(ErrProtocol, "CSRF token not found in pgAdmin response (unsupported pgAdmin version?)")
	}
	if c.S.CSRF != string(m[1]) {
		c.S.CSRF = string(m[1])
		c.Changed = true
	}
	return nil
}

var (
	loginCSRFRe = regexp.MustCompile(`"csrfToken"\s*:\s*"([^"]+)"`)
	flashRe     = regexp.MustCompile(`"messages"\s*:\s*\[\s*\[\s*"[^"]*"\s*,\s*"((?:[^"\\]|\\.)*)"`)
)

// Login performs the internal (email/password) login. It never retries:
// pgAdmin locks accounts after repeated failures.
func (c *Client) Login(ctx context.Context, email, password string) error {
	c.S.Cookies = map[string]string{}
	c.S.CSRF = ""
	r, err := c.send(ctx, "GET", "/login", nil, "", false)
	if err != nil {
		return err
	}
	if r.Status != 200 {
		return newErr(ErrProtocol, "unexpected HTTP %d from %s/login (is this a pgAdmin 4 server-mode URL?)", r.Status, c.base)
	}
	m := loginCSRFRe.FindSubmatch(r.Body)
	if m == nil {
		return newErr(ErrProtocol, "login form CSRF token not found (desktop mode or unsupported pgAdmin version?)")
	}
	form := url.Values{"email": {email}, "password": {password}, "csrf_token": {string(m[1])}, "internal_button": {"Login"}}
	r, err = c.send(ctx, "POST", "/authenticate/login", strings.NewReader(form.Encode()), "application/x-www-form-urlencoded", false)
	if err != nil {
		return err
	}
	if r.Status/100 != 3 {
		return newErr(ErrProtocol, "unexpected HTTP %d from login endpoint", r.Status)
	}
	if strings.Contains(r.Location, "/login") {
		msg := "incorrect email or password"
		if f, err2 := c.send(ctx, "GET", "/login", nil, "", false); err2 == nil {
			if fm := flashRe.FindSubmatch(f.Body); fm != nil {
				var s string
				if json.Unmarshal([]byte(`"`+string(fm[1])+`"`), &s) == nil && s != "" {
					msg = s
				}
			}
		}
		return newErr(ErrLoginFailed, "%s", msg)
	}
	if strings.Contains(r.Location, "/mfa") {
		return newErr(ErrLoginFailed, "pgAdmin requires MFA for this account; use `pgadmin-cli auth set-cookie` with a browser session instead")
	}
	c.S.Email = email
	return c.RefreshCSRF(ctx)
}

var emailRe = regexp.MustCompile(`'email'\s*:\s*'([^']*)'`)

// CurrentUser returns the email of the logged-in pgAdmin user.
func (c *Client) CurrentUser(ctx context.Context) (string, error) {
	r, err := c.api(ctx, "GET", "/user_management/current_user.js", nil)
	if err != nil {
		return "", err
	}
	if m := emailRe.FindSubmatch(r.Body); m != nil {
		return string(m[1]), nil
	}
	return c.S.Email, nil
}

func (c *Client) Logout(ctx context.Context) {
	_, _ = c.send(ctx, "GET", "/logout", nil, "", false)
}

type envelope struct {
	Success  int             `json:"success"`
	ErrMsg   string          `json:"errormsg"`
	Info     string          `json:"info"`
	Result   json.RawMessage `json:"result"`
	Data     json.RawMessage `json:"data"`
	httpCode int
}

func decodeEnvelope(r *rawResp) (*envelope, error) {
	var e envelope
	if err := json.Unmarshal(r.Body, &e); err != nil {
		snippet := string(r.Body)
		if len(snippet) > 200 {
			snippet = snippet[:200]
		}
		return nil, newErr(ErrProtocol, "unexpected non-JSON response (HTTP %d): %s", r.Status, strings.TrimSpace(snippet))
	}
	e.httpCode = r.Status
	return &e, nil
}

type Server struct {
	Gid       int    `json:"-"`
	Sid       int    `json:"-"`
	Group     string `json:"group"`
	Name      string `json:"server"`
	Connected bool   `json:"connected"`
	MaintDB   string `json:"maintenance_db"`
	User      string `json:"user"`
}

type node struct {
	ID        json.RawMessage `json:"_id"`
	Label     string          `json:"label"`
	Connected bool            `json:"connected"`
	DB        string          `json:"db"`
	User      json.RawMessage `json:"user"`
	AllowConn *bool           `json:"allowConn"`
}

func (n node) intID() int {
	var i int
	if json.Unmarshal(n.ID, &i) == nil {
		return i
	}
	var s string
	if json.Unmarshal(n.ID, &s) == nil {
		fmt.Sscanf(s, "%d", &i)
	}
	return i
}

func (c *Client) nodes(ctx context.Context, path string) ([]node, error) {
	r, err := c.api(ctx, "GET", path, nil)
	if err != nil {
		return nil, err
	}
	e, err := decodeEnvelope(r)
	if err != nil {
		return nil, err
	}
	if e.Success != 1 {
		return nil, newErr(ErrProtocol, "pgAdmin error listing %s: %s", path, e.ErrMsg)
	}
	payload := e.Data
	if len(bytes.TrimSpace(payload)) == 0 || string(bytes.TrimSpace(payload)) == "null" {
		// Some node endpoints (e.g. servers) return the list in "result" instead of "data".
		payload = e.Result
	}
	var ns []node
	if len(bytes.TrimSpace(payload)) == 0 || string(bytes.TrimSpace(payload)) == "null" {
		return ns, nil
	}
	if err := json.Unmarshal(payload, &ns); err != nil {
		return nil, newErr(ErrProtocol, "decode %s: %v", path, err)
	}
	return ns, nil
}

// Servers lists all servers registered in pgAdmin for the logged-in user.
func (c *Client) Servers(ctx context.Context) ([]Server, error) {
	groups, err := c.nodes(ctx, "/browser/server_group/nodes/")
	if err != nil {
		return nil, err
	}
	var out []Server
	for _, g := range groups {
		ss, err := c.nodes(ctx, fmt.Sprintf("/browser/server/nodes/%d/", g.intID()))
		if err != nil {
			return nil, err
		}
		for _, s := range ss {
			srv := Server{Gid: g.intID(), Sid: s.intID(), Group: g.Label, Name: s.Label, Connected: s.Connected, MaintDB: s.DB}
			var u struct {
				Name string `json:"name"`
			}
			if json.Unmarshal(s.User, &u) == nil {
				srv.User = u.Name
			}
			out = append(out, srv)
		}
	}
	return out, nil
}

// ConnectServer asks pgAdmin to connect to a server. password may be empty
// when pgAdmin has a saved password or the server needs none.
func (c *Client) ConnectServer(ctx context.Context, s Server, password string) error {
	payload := map[string]any{}
	if password != "" {
		payload["password"] = password
		payload["save_password"] = false
	}
	r, err := c.api(ctx, "POST", fmt.Sprintf("/browser/server/connect/%d/%d", s.Gid, s.Sid), payload)
	if err != nil {
		return err
	}
	e, err := decodeEnvelope(r)
	if err != nil {
		return err
	}
	if e.Success == 1 {
		return nil
	}
	var res struct {
		ErrMsg   *string `json:"errmsg"`
		Prompt   bool    `json:"prompt_password"`
		Username string  `json:"username"`
	}
	_ = json.Unmarshal(e.Result, &res)
	msg := e.ErrMsg
	if res.ErrMsg != nil && *res.ErrMsg != "" {
		msg = *res.ErrMsg
	}
	if r.Status == 428 || res.Prompt {
		if password == "" {
			return &Error{Kind: ErrNeedPassword, Msg: fmt.Sprintf("server %q needs the database password for user %q", s.Name, res.Username)}
		}
		return &Error{Kind: ErrConnect, Msg: fmt.Sprintf("connect to server %q as %q failed: %s", s.Name, res.Username, msg)}
	}
	return &Error{Kind: ErrConnect, Msg: fmt.Sprintf("connect to server %q failed: %s", s.Name, msg)}
}

type Database struct {
	Did       int    `json:"-"`
	Name      string `json:"database"`
	Connected bool   `json:"connected"`
}

func (c *Client) Databases(ctx context.Context, s Server) ([]Database, error) {
	ns, err := c.nodes(ctx, fmt.Sprintf("/browser/database/nodes/%d/%d/", s.Gid, s.Sid))
	if err != nil {
		return nil, err
	}
	out := make([]Database, 0, len(ns))
	for _, n := range ns {
		out = append(out, Database{Did: n.intID(), Name: n.Label, Connected: n.Connected})
	}
	return out, nil
}
