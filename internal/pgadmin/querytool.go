package pgadmin

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type Column struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

type Result struct {
	Columns  []Column
	Rows     [][]any
	Total    int    // total rows produced (SELECT/RETURNING), as reported by pgAdmin
	Tag      string // command status, e.g. "UPDATE 3", when no rows are returned
	Messages string // NOTICE/RAISE output
}

var tagRe = regexp.MustCompile(`^(?:INSERT \d+|UPDATE|DELETE|MERGE|SELECT|COPY|FETCH|MOVE) (\d+)$`)

// Affected returns the number of rows affected/returned.
func (r *Result) Affected() int {
	if m := tagRe.FindStringSubmatch(strings.TrimSpace(r.Tag)); m != nil {
		n, _ := strconv.Atoi(m[1])
		return n
	}
	if r.Columns != nil {
		if r.Total > len(r.Rows) {
			return r.Total
		}
		return len(r.Rows)
	}
	return 0
}

type QueryTool struct {
	c       *Client
	TransID int
	Server  Server
	DB      Database
}

func randTransID() int {
	n, err := rand.Int(rand.Reader, big.NewInt(9_000_000))
	if err != nil {
		return int(time.Now().UnixNano()%9_000_000) + 1_000_000
	}
	return int(n.Int64()) + 1_000_000
}

// OpenQueryTool creates a Query Tool transaction on the given database.
func (c *Client) OpenQueryTool(ctx context.Context, s Server, d Database) (*QueryTool, error) {
	q := &QueryTool{c: c, TransID: randTransID(), Server: s, DB: d}
	r, err := c.api(ctx, "POST", fmt.Sprintf("/sqleditor/initialize/sqleditor/%d/%d/%d/%d", q.TransID, s.Gid, s.Sid, d.Did),
		map[string]any{"dbname": d.Name})
	if err != nil {
		return nil, err
	}
	e, err := decodeEnvelope(r)
	if err != nil {
		return nil, err
	}
	if r.Status == 428 {
		return nil, &Error{Kind: ErrNeedPassword, Msg: fmt.Sprintf("server %q needs the database password", s.Name)}
	}
	if e.Success != 1 {
		return nil, &Error{Kind: ErrConnect, Msg: fmt.Sprintf("open Query Tool on %s/%s failed: %s", s.Name, d.Name, firstNonEmpty(e.ErrMsg, string(e.Result)))}
	}
	// Make pgAdmin's behaviour independent of the user's Query Tool preferences:
	// pgadmin-cli issues BEGIN/COMMIT/ROLLBACK itself.
	_, _ = c.api(ctx, "POST", fmt.Sprintf("/sqleditor/auto_commit/%d", q.TransID), true)
	_, _ = c.api(ctx, "POST", fmt.Sprintf("/sqleditor/auto_rollback/%d", q.TransID), false)
	return q, nil
}

func firstNonEmpty(s ...string) string {
	for _, v := range s {
		if strings.TrimSpace(v) != "" && v != "null" {
			return v
		}
	}
	return "unknown error"
}

type pollData struct {
	Status       string          `json:"status"`
	Result       json.RawMessage `json:"result"`
	RowsAffected int             `json:"rows_affected"`
	FetchedTo    int             `json:"rows_fetched_to"`
	Additional   *string         `json:"additional_messages"`
	ColInfo      []struct {
		Name     string `json:"name"`
		TypeCode int    `json:"type_code"`
	} `json:"colinfo"`
	Types json.RawMessage `json:"types"`
}

func decodeRows(raw json.RawMessage) ([][]any, string, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return nil, "", false
	}
	if raw[0] == '"' {
		var s string
		_ = json.Unmarshal(raw, &s)
		return nil, s, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var rows [][]any
	if err := dec.Decode(&rows); err != nil {
		return nil, "", false
	}
	return rows, "", true
}

// Run executes one SQL string and waits for completion. When the statement
// returns rows, up to maxRows rows are fetched.
func (q *QueryTool) Run(ctx context.Context, sql string, maxRows int) (*Result, error) {
	r, err := q.c.api(ctx, "POST", fmt.Sprintf("/sqleditor/query_tool/start/%d", q.TransID),
		map[string]any{"sql": sql, "explain_plan": nil})
	if err != nil {
		return nil, err
	}
	e, err := decodeEnvelope(r)
	if err != nil {
		return nil, err
	}
	if r.Status == 404 && e.Info == "DATAGRID_TRANSACTION_REQUIRED" {
		return nil, &Error{Kind: ErrTransLost, Msg: "pgAdmin lost the Query Tool transaction (concurrent use of the same pgAdmin session?)"}
	}
	if r.Status == 428 {
		return nil, &Error{Kind: ErrNeedPassword, Msg: "database password required"}
	}
	if e.Success != 1 {
		return nil, &Error{Kind: ErrProtocol, Msg: "pgAdmin refused to start the query: " + firstNonEmpty(e.ErrMsg, e.Info)}
	}

	wait := 25 * time.Millisecond
	for {
		select {
		case <-ctx.Done():
			q.cancel()
			return nil, &Error{Kind: ErrTimeout, Msg: "query did not finish within the client timeout; it was cancelled"}
		case <-time.After(wait):
		}
		if wait < 400*time.Millisecond {
			wait = wait * 3 / 2
		}
		r, err := q.c.api(ctx, "GET", fmt.Sprintf("/sqleditor/poll/%d", q.TransID), nil)
		if err != nil {
			if pe, ok := err.(*Error); ok && pe.Kind == ErrTimeout {
				q.cancel()
			}
			return nil, err
		}
		e, err := decodeEnvelope(r)
		if err != nil {
			return nil, err
		}
		if r.Status == 404 && e.Info == "DATAGRID_TRANSACTION_REQUIRED" {
			return nil, &Error{Kind: ErrTransLost, Msg: "pgAdmin lost the Query Tool transaction (concurrent use of the same pgAdmin session?)"}
		}
		if r.Status == 503 {
			return nil, &Error{Kind: ErrConnect, Msg: "pgAdmin lost the connection to the database server: " + e.ErrMsg}
		}
		if e.Success != 1 {
			return nil, parseSQLError(e.ErrMsg)
		}
		var d pollData
		if err := json.Unmarshal(e.Data, &d); err != nil {
			return nil, newErr(ErrProtocol, "decode poll response: %v", err)
		}
		switch d.Status {
		case "Busy":
			continue
		case "Cancel":
			return nil, &Error{Kind: ErrTimeout, Msg: "query was cancelled"}
		case "NotConnected":
			var s string
			_ = json.Unmarshal(d.Result, &s)
			return nil, &Error{Kind: ErrConnect, Msg: "pgAdmin is not connected to the database: " + s}
		case "Success":
		default:
			return nil, newErr(ErrProtocol, "unexpected poll status %q", d.Status)
		}
		res := &Result{Total: d.RowsAffected}
		if d.Additional != nil {
			res.Messages = *d.Additional
		}
		rows, tag, isRows := decodeRows(d.Result)
		if d.ColInfo != nil {
			types := map[int]string{}
			var tl []struct {
				Oid     int    `json:"oid"`
				Typname string `json:"typname"`
			}
			if json.Unmarshal(d.Types, &tl) == nil {
				for _, t := range tl {
					types[t.Oid] = t.Typname
				}
			}
			for _, ci := range d.ColInfo {
				res.Columns = append(res.Columns, Column{Name: ci.Name, Type: types[ci.TypeCode]})
			}
			if rows == nil {
				rows = [][]any{}
			}
		}
		if !isRows {
			// pgAdmin prefixes the command status with any NOTICE output.
			lines := strings.Split(strings.TrimSpace(tag), "\n")
			res.Tag = strings.TrimSpace(lines[len(lines)-1])
		}
		res.Rows = rows
		if isRows && res.Total > len(rows) && maxRows > len(rows) {
			more, err := q.fetchFromStart(ctx, maxRows)
			if err != nil {
				return nil, err
			}
			res.Rows = more
		}
		if maxRows > 0 && len(res.Rows) > maxRows {
			res.Rows = res.Rows[:maxRows]
		}
		return res, nil
	}
}

func (q *QueryTool) fetchFromStart(ctx context.Context, limit int) ([][]any, error) {
	r, err := q.c.api(ctx, "GET", fmt.Sprintf("/sqleditor/fetch_all_from_start/%d/%d", q.TransID, limit), nil)
	if err != nil {
		return nil, err
	}
	e, err := decodeEnvelope(r)
	if err != nil {
		return nil, err
	}
	if e.Success != 1 {
		return nil, newErr(ErrProtocol, "fetch rows: %s", e.ErrMsg)
	}
	var d struct {
		Result json.RawMessage `json:"result"`
	}
	_ = json.Unmarshal(e.Data, &d)
	rows, _, _ := decodeRows(d.Result)
	return rows, nil
}

func (q *QueryTool) cancel() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _ = q.c.api(ctx, "POST", fmt.Sprintf("/sqleditor/cancel/%d", q.TransID), nil)
}

// Close releases the Query Tool connection; PostgreSQL rolls back anything uncommitted.
func (q *QueryTool) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, _ = q.c.api(ctx, "DELETE", fmt.Sprintf("/sqleditor/close/%d", q.TransID), nil)
}

var sqlStateRe = regexp.MustCompile(`SQL state: ([0-9A-Z]{5})`)

func parseSQLError(msg string) *Error {
	e := &Error{Kind: ErrSQL}
	if m := sqlStateRe.FindStringSubmatch(msg); m != nil {
		e.SQLState = m[1]
	}
	lines := strings.Split(strings.ReplaceAll(msg, "\r", ""), "\n")
	var detail []string
	for i, l := range lines {
		t := strings.TrimSpace(l)
		if e.Msg == "" {
			if t == "" {
				continue
			}
			e.Msg = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(t, "ERROR:"), "错误:"))
			continue
		}
		if t == "" {
			break
		}
		if strings.HasPrefix(t, "DETAIL:") || strings.HasPrefix(t, "HINT:") || strings.HasPrefix(t, "LINE ") ||
			strings.HasPrefix(t, "详细信息:") || strings.HasPrefix(t, "提示:") || strings.HasPrefix(t, "CONTEXT:") {
			detail = append(detail, t)
			if strings.HasPrefix(t, "LINE ") && i+1 < len(lines) && strings.TrimSpace(lines[i+1]) == "^" {
				detail = append(detail, strings.TrimRight(lines[i+1], " "))
			}
		}
	}
	if e.Msg == "" {
		e.Msg = "query failed"
	}
	switch e.SQLState {
	case "57014":
		e.Kind = ErrTimeout
	}
	e.Detail = strings.Join(detail, "\n")
	return e
}
