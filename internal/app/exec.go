package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	pg "github.com/pganalyze/pg_query_go/v6"

	"pgadmin-cli/internal/output"
	"pgadmin-cli/internal/pgadmin"
	"pgadmin-cli/internal/sqlguard"
	"pgadmin-cli/internal/state"
	"pgadmin-cli/internal/tty"
)

const (
	planTTL          = 30 * time.Minute
	highRiskRows     = 100
	defaultMaxRows   = 100
	maxMaxRows       = 10000
	defaultPreview   = 20
	riskLow          = "LOW"
	riskHigh         = "HIGH"
	unknownRows      = -1
	previewValueCols = 60
)

// Plan is a previewed write statement waiting for human approval.
type Plan struct {
	ID          string    `json:"id"`
	CreatedAt   time.Time `json:"created_at"`
	ExpiresAt   time.Time `json:"expires_at"`
	Target      string    `json:"target"`
	SQL         string    `json:"sql"`
	Class       string    `json:"class"`
	Kind        string    `json:"kind"`
	Objects     []string  `json:"objects,omitempty"`
	Rows        int       `json:"rows"`
	MaxRows     int       `json:"max_rows"`
	Fingerprint string    `json:"fingerprint,omitempty"`
	Risk        string    `json:"risk"`
	Warnings    []string  `json:"warnings,omitempty"`
	Preview     string    `json:"preview"`
	PreviewRows int       `json:"preview_rows"`
	CreatedBy   string    `json:"created_by,omitempty"`
}

// preview is the result of a dry run.
type preview struct {
	an          *sqlguard.Analysis
	target      string
	rows        int
	fingerprint string
	risk        string
	warnings    []string
	sampleCols  []output.Column
	sample      [][]any
	sampleNote  string
}

func newPlanID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func fingerprintSQL(before string) string {
	c := sqlguard.QuoteIdent(sqlguard.CtidColumn)
	return "SELECT count(DISTINCT " + c + ") AS n, md5(coalesce(string_agg(DISTINCT " + c + ", ',' ORDER BY " + c + "), '')) AS h FROM (" + before + ") s"
}

func cellStr(v any) string {
	s, ok := output.Text(v)
	if !ok {
		return "NULL"
	}
	return s
}

func colIndex(cols []pgadmin.Column, name string) int {
	for i, c := range cols {
		if c.Name == name {
			return i
		}
	}
	return -1
}

// impact collects warnings about side effects (triggers, cascades, dependencies) for a DML target.
func (a *App) dmlImpact(ctx context.Context, q *pgadmin.QueryTool, p *preview, rel string) ([]string, error) {
	kind := p.an.Kind
	bit := map[string]int{"INSERT": 4, "DELETE": 8, "UPDATE": 16}[kind]
	res, err := q.Run(ctx, `SELECT a.attname FROM pg_catalog.pg_index i
JOIN pg_catalog.pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = ANY(i.indkey)
WHERE i.indrelid = `+rel+` AND i.indisprimary ORDER BY array_position(i.indkey::int2[], a.attnum)`, 100)
	if err != nil {
		return nil, err
	}
	var pk []string
	for _, r := range res.Rows {
		pk = append(pk, cellStr(r[0]))
	}
	if bit != 0 {
		res, err = q.Run(ctx, fmt.Sprintf(`SELECT tgname, pg_catalog.pg_get_triggerdef(oid, true) FROM pg_catalog.pg_trigger
WHERE tgrelid = %s AND NOT tgisinternal AND tgenabled <> 'D' AND (tgtype & %d) <> 0 ORDER BY 1`, rel, bit), 100)
		if err != nil {
			return nil, err
		}
		for _, r := range res.Rows {
			p.warnings = append(p.warnings, fmt.Sprintf("trigger %s will fire: %s", cellStr(r[0]), cellStr(r[1])))
		}
	}
	if kind == "DELETE" || kind == "UPDATE" {
		col := "confdeltype"
		if kind == "UPDATE" {
			col = "confupdtype"
		}
		res, err = q.Run(ctx, `SELECT conrelid::regclass::text, conname, `+col+`::text FROM pg_catalog.pg_constraint
WHERE contype = 'f' AND confrelid = `+rel+` AND `+col+` IN ('c','n','d') ORDER BY 1, 2`, 100)
		if err != nil {
			return nil, err
		}
		action := map[string]string{"c": "CASCADE", "n": "SET NULL", "d": "SET DEFAULT"}
		for _, r := range res.Rows {
			w := fmt.Sprintf("foreign key %s on %s is ON %s %s: rows there change too (not counted above)", cellStr(r[1]), cellStr(r[0]), kind, action[cellStr(r[2])])
			p.warnings = append(p.warnings, w)
			if action[cellStr(r[2])] == "CASCADE" {
				p.risk = riskHigh
			}
		}
	}
	return pk, nil
}

func (a *App) ddlImpact(ctx context.Context, q *pgadmin.QueryTool, p *preview) error {
	stmt := p.an.Stmt()
	if d := stmt.GetDropStmt(); d != nil && d.Behavior == pg.DropBehavior_DROP_CASCADE {
		p.warnings = append(p.warnings, "CASCADE: dependent objects are dropped as well")
	}
	if t := stmt.GetTruncateStmt(); t != nil && t.Behavior == pg.DropBehavior_DROP_CASCADE {
		p.warnings = append(p.warnings, "CASCADE: tables referencing these tables are truncated as well")
	}
	destructive := stmt.GetDropStmt() != nil || stmt.GetTruncateStmt() != nil
	for _, obj := range p.an.Targets {
		if obj == "" {
			continue
		}
		rel := "to_regclass(" + sqlguard.QualifiedLiteral(obj) + ")"
		res, err := q.Run(ctx, `SELECT c.oid::regclass::text, c.relkind::text,
  CASE WHEN c.reltuples < 0 THEN NULL ELSE c.reltuples::bigint END,
  pg_catalog.pg_size_pretty(pg_catalog.pg_total_relation_size(c.oid))
FROM pg_catalog.pg_class c WHERE c.oid = `+rel, 1)
		if err != nil {
			return err
		}
		if len(res.Rows) == 0 {
			continue
		}
		r := res.Rows[0]
		if destructive && (cellStr(r[1]) == "r" || cellStr(r[1]) == "p" || cellStr(r[1]) == "m") {
			p.warnings = append(p.warnings, fmt.Sprintf("%s holds ~%s rows (%s) that will be removed", cellStr(r[0]), strings.Replace(cellStr(r[2]), "NULL", "?", 1), cellStr(r[3])))
		}
		res, err = q.Run(ctx, `SELECT DISTINCT dc.oid::regclass::text FROM pg_catalog.pg_depend d
JOIN pg_catalog.pg_rewrite rw ON rw.oid = d.objid JOIN pg_catalog.pg_class dc ON dc.oid = rw.ev_class
WHERE d.refobjid = `+rel+` AND d.classid = 'pg_catalog.pg_rewrite'::regclass AND dc.oid <> `+rel+` ORDER BY 1`, 100)
		if err != nil {
			return err
		}
		var deps []string
		for _, r := range res.Rows {
			deps = append(deps, cellStr(r[0]))
		}
		if len(deps) > 0 {
			p.warnings = append(p.warnings, fmt.Sprintf("views depending on %s: %s", obj, strings.Join(deps, ", ")))
		}
		res, err = q.Run(ctx, `SELECT conrelid::regclass::text || ' (' || conname || ')' FROM pg_catalog.pg_constraint
WHERE contype = 'f' AND confrelid = `+rel+` AND conrelid <> confrelid ORDER BY 1`, 100)
		if err != nil {
			return err
		}
		if len(res.Rows) > 0 && destructive {
			var fks []string
			for _, r := range res.Rows {
				fks = append(fks, cellStr(r[0]))
			}
			p.warnings = append(p.warnings, fmt.Sprintf("referenced by foreign keys: %s", strings.Join(fks, ", ")))
		}
	}
	return nil
}

// dryRun executes the statement inside a transaction that is always rolled back,
// and collects what it would change. It must be called inside withQT.
func (a *App) dryRun(ctx context.Context, q *pgadmin.QueryTool, an *sqlguard.Analysis, t *target, maxRows, previewRows int) (*preview, error) {
	p := &preview{an: an, target: t.Label, risk: riskLow, rows: unknownRows}
	if err := a.checkServerSupports(ctx, q, an); err != nil {
		return nil, err
	}
	if err := a.begin(ctx, q, false); err != nil {
		return nil, err
	}
	defer func() {
		bg, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = q.Run(bg, "ROLLBACK", 0)
	}()
	if an.Class == sqlguard.ClassDDL {
		p.risk = riskHigh
		if err := a.ddlImpact(ctx, q, p); err != nil {
			return nil, err
		}
		res, err := q.Run(ctx, an.SQL, 0)
		if err != nil {
			return nil, err
		}
		p.sampleNote = "dry run OK: " + firstNonEmpty(res.Tag, an.Kind)
		for _, l := range strings.Split(strings.TrimSpace(res.Messages), "\n") {
			if l = strings.TrimSpace(l); l != "" {
				p.warnings = append(p.warnings, "server notice: "+l)
			}
		}
		return p, nil
	}

	rel := "to_regclass(" + sqlguard.QualifiedLiteral(an.Targets[0]) + ")"
	pk, err := a.dmlImpact(ctx, q, p, rel)
	if err != nil {
		return nil, err
	}
	var before *pgadmin.Result
	if bsql := an.BeforeSQL(); bsql != "" {
		fp, err := q.Run(ctx, fingerprintSQL(bsql), 1)
		if err != nil {
			return nil, err
		}
		n, _ := strconv.Atoi(cellStr(fp.Rows[0][0]))
		p.rows, p.fingerprint = n, cellStr(fp.Rows[0][1])
		if n > maxRows {
			return p, nil
		}
		if an.Kind == "UPDATE" && len(pk) > 0 && n > 0 {
			if before, err = q.Run(ctx, bsql, maxRows+1); err != nil {
				return nil, err
			}
		}
	}
	res, err := q.Run(ctx, an.DryRunSQL(), maxRows+1)
	if err != nil {
		return nil, err
	}
	affected := res.Affected()
	if p.rows >= 0 && affected != p.rows {
		p.warnings = append(p.warnings, fmt.Sprintf("the WHERE clause matches %d rows but the statement changes %d", p.rows, affected))
	}
	p.rows = affected
	if an.Kind == "INSERT" {
		p.fingerprint = "rows:" + strconv.Itoa(affected)
	}
	if affected > highRiskRows {
		p.risk = riskHigh
	}
	if affected == 0 || affected > maxRows {
		return p, nil
	}
	switch {
	case an.Kind == "UPDATE" && before != nil:
		p.buildDiff(before, res, pk, an.SetColumns(), previewRows)
	case an.Kind == "UPDATE":
		p.warnings = append(p.warnings, "table has no primary key: showing new values only")
		p.setSample(res, previewRows, "")
	case an.Kind == "DELETE":
		p.setSample(res, previewRows, sqlguard.CtidColumn)
	default:
		p.setSample(res, previewRows, "")
	}
	return p, nil
}

func (p *preview) setSample(res *pgadmin.Result, n int, skip string) {
	keep := []int{}
	for i, c := range res.Columns {
		if c.Name != skip {
			keep = append(keep, i)
			p.sampleCols = append(p.sampleCols, output.Column{Name: c.Name, Type: c.Type})
		}
	}
	for i, r := range res.Rows {
		if i >= n {
			break
		}
		row := make([]any, len(keep))
		for j, k := range keep {
			row[j] = r[k]
		}
		p.sample = append(p.sample, row)
	}
	p.sampleNote = fmt.Sprintf("%s rows (showing %d of %d)", strings.ToLower(p.an.Kind)+"d", len(p.sample), p.rows)
	if p.an.Kind == "DELETE" {
		p.sampleNote = fmt.Sprintf("rows to delete (showing %d of %d)", len(p.sample), p.rows)
	} else if p.an.Kind == "INSERT" {
		p.sampleNote = fmt.Sprintf("rows to insert (showing %d of %d)", len(p.sample), p.rows)
	} else if p.an.Kind == "UPDATE" {
		p.sampleNote = fmt.Sprintf("rows after update (showing %d of %d)", len(p.sample), p.rows)
	}
}

// buildDiff aligns before/after rows by primary key and lists changed columns only.
func (p *preview) buildDiff(before, after *pgadmin.Result, pk, setCols []string, n int) {
	key := func(cols []pgadmin.Column, r []any) (string, bool) {
		parts := make([]string, len(pk))
		for i, k := range pk {
			j := colIndex(cols, k)
			if j < 0 {
				return "", false
			}
			parts[i] = k + "=" + cellStr(r[j])
		}
		return strings.Join(parts, ","), true
	}
	afterBy := map[string][]any{}
	for _, r := range after.Rows {
		if k, ok := key(after.Columns, r); ok {
			afterBy[k] = r
		}
	}
	p.sampleCols = []output.Column{{Name: "key"}, {Name: "column"}, {Name: "before"}, {Name: "after"}}
	shown, changedRows := 0, 0
	for _, br := range before.Rows {
		k, ok := key(before.Columns, br)
		if !ok {
			continue
		}
		ar, ok := afterBy[k]
		if !ok {
			continue
		}
		changed := false
		for _, ac := range after.Columns {
			bi, ai := colIndex(before.Columns, ac.Name), colIndex(after.Columns, ac.Name)
			if bi < 0 || ai < 0 {
				continue
			}
			bv, av := cellStr(br[bi]), cellStr(ar[ai])
			if bv == av {
				continue
			}
			changed = true
			if shown < n {
				p.sample = append(p.sample, []any{k, ac.Name, br[bi], ar[ai]})
			}
		}
		if changed {
			if shown < n {
				shown++
			}
			changedRows++
		}
	}
	p.sampleNote = fmt.Sprintf("changes (showing %d of %d rows; %d rows have no actual value change)", shown, p.rows, p.rows-changedRows)
	if p.rows == changedRows {
		p.sampleNote = fmt.Sprintf("changes (showing %d of %d rows)", shown, p.rows)
	}
	_ = setCols
}

func truncateCell(v any) any {
	s, ok := output.Text(v)
	if !ok {
		return nil
	}
	r := []rune(s)
	if len(r) > previewValueCols {
		return string(r[:previewValueCols-1]) + "…"
	}
	return s
}

func (p *preview) confirmWord() string {
	if p.risk == riskHigh {
		if len(p.an.Targets) > 0 && p.an.Targets[0] != "" {
			return p.an.Targets[0]
		}
	}
	return "yes"
}

// showWord quotes a word the human has to type. Names that already contain
// double quotes (quoted identifiers such as "My.Table") are shown as they are.
func showWord(w string) string {
	if strings.Contains(w, `"`) {
		return w
	}
	return strconv.Quote(w)
}

// render produces the human/agent readable preview.
func (p *preview) render(plan *Plan, maxRows int) string {
	var b strings.Builder
	if plan != nil {
		fmt.Fprintf(&b, "plan:      %s (expires %s)\n", plan.ID, plan.ExpiresAt.Local().Format("2006-01-02 15:04:05"))
	}
	fmt.Fprintf(&b, "target:    %s\n", p.target)
	fmt.Fprintf(&b, "statement: %s\n", strings.ReplaceAll(strings.TrimSpace(p.an.SQL), "\n", "\n           "))
	kind := p.an.Kind
	if len(p.an.Targets) > 0 {
		kind += " on " + strings.Join(p.an.Targets, ", ")
	}
	fmt.Fprintf(&b, "kind:      %s (%s)\n", kind, p.an.Class)
	if p.rows >= 0 {
		fmt.Fprintf(&b, "rows:      %d (limit %d)\n", p.rows, maxRows)
	} else {
		fmt.Fprintf(&b, "rows:      n/a (DDL)\n")
	}
	how := `type "yes"`
	if w := p.confirmWord(); w != "yes" {
		how = "type the table name " + showWord(w)
	}
	if p.rows != 0 {
		fmt.Fprintf(&b, "risk:      %s (approval: %s, then the write passphrase)\n", p.risk, how)
	}
	for _, w := range p.warnings {
		fmt.Fprintf(&b, "warning:   %s\n", w)
	}
	if p.sampleNote != "" && len(p.sampleCols) == 0 {
		fmt.Fprintf(&b, "\n%s\n", p.sampleNote)
	}
	if len(p.sampleCols) > 0 {
		fmt.Fprintf(&b, "\n%s:\n", p.sampleNote)
		rows := make([][]any, len(p.sample))
		for i, r := range p.sample {
			rows[i] = make([]any, len(r))
			for j, v := range r {
				rows[i][j] = truncateCell(v)
			}
		}
		_ = output.TableRows(&b, p.sampleCols, rows)
	}
	return b.String()
}

func (p *preview) json(plan *Plan, maxRows int) string {
	m := map[string]any{
		"target": p.target, "statement": p.an.SQL, "class": p.an.Class, "kind": p.an.Kind,
		"objects": p.an.Targets, "rows": p.rows, "max_rows": maxRows, "risk": p.risk, "warnings": p.warnings,
	}
	if plan != nil {
		m["plan_id"], m["expires_at"] = plan.ID, plan.ExpiresAt.Format(time.RFC3339)
		m["approve_command"] = "pgadmin-cli approve " + plan.ID
	}
	if len(p.sampleCols) > 0 {
		var sb strings.Builder
		_ = output.JSONRows(&sb, p.sampleCols, p.sample)
		m["sample"] = json.RawMessage(sb.String())
		m["sample_note"] = p.sampleNote
	} else if p.sampleNote != "" {
		m["sample_note"] = p.sampleNote
	}
	b, _ := json.MarshalIndent(m, "", "  ")
	return string(b) + "\n"
}

func (a *App) loadPlan(id string) (*Plan, error) {
	if len(id) != 8 || strings.Trim(id, "0123456789abcdef") != "" {
		return nil, errf("PLAN_NOT_FOUND", "list pending plans with `pgadmin-cli plans ls`", "invalid plan id %q", id)
	}
	var p Plan
	if err := a.st.ReadJSON(a.st.PlanFile(id), &p); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, errf("PLAN_NOT_FOUND", "plans are single-use and expire after 30 minutes; re-run `pgadmin-cli exec`", "plan %s not found", id)
		}
		return nil, errf("STATE", "", "%v", err)
	}
	return &p, nil
}

func (a *App) audit(event string, kv map[string]any) {
	kv["event"] = event
	_ = a.st.AppendAudit(kv)
}

func (a *App) checkWritable(label string) error {
	g, err := a.st.LoadGuard()
	if err != nil {
		return errf("STATE", "", "%v", err)
	}
	if g.IsLocked(label) {
		return errf("DB_LOCKED", "a human can lift it with `pgadmin-cli unlock -d '"+label+"'`", "writes (including dry runs) to %s are locked", label)
	}
	return nil
}

func cmdExec(a *App, ctx context.Context) error {
	maxRows, err := a.p.intVal("exec", "max-rows", defaultMaxRows, 1, maxMaxRows)
	if err != nil {
		return err
	}
	previewRows, err := a.p.intVal("exec", "preview-rows", defaultPreview, 0, 1000)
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
	if an.Class == sqlguard.ClassRead {
		return errf("USE_QUERY", "use `pgadmin-cli query` for read-only statements", "%s does not modify data", an.Kind)
	}
	if an.Class != sqlguard.ClassDML && an.Class != sqlguard.ClassDDL {
		return errf(sqlguard.CodeForbidden, "", "%s is not allowed", an.Kind)
	}
	dry := a.p.has("dry-run")
	g, err := a.st.LoadGuard()
	if err != nil {
		return errf("STATE", "", "%v", err)
	}
	if !dry && !g.Initialized() {
		return errf("GUARD_NOT_INITIALIZED", "a human must run `pgadmin-cli guard init` in a terminal once (sets the write passphrase); --dry-run works without it",
			"writes are disabled until the write guard is initialized")
	}

	var p *preview
	var t *target
	err = a.withQT(ctx, func(c *pgadmin.Client, tg *target, q *pgadmin.QueryTool) error {
		t = tg
		// A dry run really executes the statement (then rolls back): it takes the
		// same locks, rewrites tables for DDL and fires triggers. A locked database
		// must therefore refuse dry runs too.
		if err := a.checkWritable(tg.Label); err != nil {
			return err
		}
		qc, cancel := a.qctx(ctx)
		defer cancel()
		var err error
		p, err = a.dryRun(qc, q, an, tg, maxRows, previewRows)
		return err
	})
	if err != nil {
		return err
	}
	if p.rows > maxRows {
		return errf("ROW_LIMIT_EXCEEDED", fmt.Sprintf("narrow the WHERE clause, or pass --max-rows N (max %d) if this many rows is really intended", maxMaxRows),
			"statement would affect %d rows, more than --max-rows %d", p.rows, maxRows)
	}
	if p.rows == 0 {
		a.printPreview(p, nil, maxRows)
		fmt.Fprintln(a.Stderr, "note: no rows would be affected; nothing to approve")
		return nil
	}
	if dry {
		a.printPreview(p, nil, maxRows)
		return nil
	}

	user := state.OSUser()
	plan := &Plan{ID: newPlanID(), CreatedAt: time.Now(), ExpiresAt: time.Now().Add(planTTL), Target: t.Label, SQL: an.SQL,
		Class: string(an.Class), Kind: an.Kind, Objects: an.Targets, Rows: p.rows, MaxRows: maxRows, Fingerprint: p.fingerprint,
		Risk: p.risk, Warnings: p.warnings, PreviewRows: previewRows, CreatedBy: user}
	plan.Preview = p.render(plan, maxRows)

	tt, terr := tty.Open()
	if terr != nil {
		if err := a.st.WriteJSON(a.st.PlanFile(plan.ID), plan); err != nil {
			return errf("STATE", "", "save plan: %v", err)
		}
		a.audit("plan_created", map[string]any{"plan": plan.ID, "target": plan.Target, "sql": plan.SQL, "rows": plan.Rows, "risk": plan.Risk})
		a.printPreview(p, plan, maxRows)
		return errf("CONFIRM_REQUIRED", fmt.Sprintf("show the preview above to a human and ask them to run in a terminal: pgadmin-cli approve %s (expires in %d minutes)", plan.ID, int(planTTL.Minutes())),
			"write statement previewed and saved as plan %s; it has NOT been executed", plan.ID)
	}
	defer tt.Close()
	a.printPreview(p, plan, maxRows)
	return a.confirmAndCommit(ctx, tt, plan, an, false)
}

func (a *App) printPreview(p *preview, plan *Plan, maxRows int) {
	if a.format() == "json" {
		fmt.Fprint(a.Stdout, p.json(plan, maxRows))
		return
	}
	fmt.Fprint(a.Stdout, p.render(plan, maxRows))
}

// confirmAndCommit asks the two confirmations on the terminal and then commits with drift checks.
func (a *App) confirmAndCommit(ctx context.Context, t *tty.TTY, plan *Plan, an *sqlguard.Analysis, fromPlan bool) error {
	word := "yes"
	if plan.Risk == riskHigh && len(plan.Objects) > 0 && plan.Objects[0] != "" {
		word = plan.Objects[0]
	}
	t.Printf("\n")
	ans, err := t.Prompt(ctx, fmt.Sprintf("[1/2] Execute this %s on %s? Type %s to continue: ", plan.Kind, plan.Target, showWord(word)))
	if err != nil || strings.TrimSpace(ans) != word {
		a.audit("rejected", map[string]any{"plan": plan.ID, "target": plan.Target, "sql": plan.SQL})
		if fromPlan {
			_ = a.st.Remove(a.st.PlanFile(plan.ID))
		}
		return errf("CONFIRM_REJECTED", "nothing was executed", "confirmation did not match")
	}
	if err := a.askPassphrase(ctx, t, "[2/2] Write passphrase: ", plan); err != nil {
		return err
	}
	if time.Now().After(plan.ExpiresAt) {
		_ = a.st.Remove(a.st.PlanFile(plan.ID))
		return errf("PLAN_EXPIRED", "re-run `pgadmin-cli exec` to create a new plan", "plan %s expired while waiting for confirmation", plan.ID)
	}
	var tag string
	err = a.withQT(ctx, func(c *pgadmin.Client, tg *target, q *pgadmin.QueryTool) error {
		if tg.Label != plan.Target {
			return errf("PLAN_DRIFT", "", "target resolved to %s, plan is for %s", tg.Label, plan.Target)
		}
		if err := a.checkWritable(tg.Label); err != nil {
			return err
		}
		qc, cancel := a.qctx(ctx)
		defer cancel()
		var err error
		tag, err = a.commit(qc, q, plan, an)
		return err
	})
	_ = a.st.Remove(a.st.PlanFile(plan.ID))
	if err != nil {
		ce := fromPgAdmin(err)
		event := "commit_failed"
		if ce.Code == "COMMIT_UNKNOWN" {
			event = "commit_unknown"
		}
		a.audit(event, map[string]any{"plan": plan.ID, "target": plan.Target, "sql": plan.SQL, "error": ce.Code + ": " + ce.Msg})
		return ce
	}
	a.audit("committed", map[string]any{"plan": plan.ID, "target": plan.Target, "sql": plan.SQL, "rows": plan.Rows, "result": tag})
	fmt.Fprintf(a.Stdout, "committed: %s\n", tag)
	return nil
}

// commit re-checks the fingerprint and row count inside the writing transaction; any mismatch rolls back.
func (a *App) commit(ctx context.Context, q *pgadmin.QueryTool, plan *Plan, an *sqlguard.Analysis) (string, error) {
	if err := a.begin(ctx, q, false); err != nil {
		return "", err
	}
	rollback := func() {
		bg, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = q.Run(bg, "ROLLBACK", 0)
	}
	if plan.Class == string(sqlguard.ClassDML) && !strings.HasPrefix(plan.Fingerprint, "rows:") && plan.Fingerprint != "" {
		fp, err := q.Run(ctx, fingerprintSQL(an.BeforeSQL()), 1)
		if err != nil {
			rollback()
			return "", err
		}
		if cellStr(fp.Rows[0][1]) != plan.Fingerprint {
			rollback()
			return "", errf("PLAN_DRIFT", "the data changed since the preview; re-run `pgadmin-cli exec` to get a fresh preview",
				"target rows changed since the preview (now %s rows match); rolled back", cellStr(fp.Rows[0][0]))
		}
	}
	res, err := q.Run(ctx, an.SQL, 0)
	if err != nil {
		rollback()
		return "", err
	}
	if plan.Class == string(sqlguard.ClassDML) {
		if got := res.Affected(); got != plan.Rows {
			rollback()
			return "", errf("PLAN_DRIFT", "re-run `pgadmin-cli exec` to get a fresh preview",
				"statement affected %d rows but %d were approved; rolled back", got, plan.Rows)
		}
	}
	tag := firstNonEmpty(res.Tag, fmt.Sprintf("%s %d", plan.Kind, res.Affected()))
	// COMMIT gets its own deadline so Ctrl-C or the query timeout cannot abandon
	// it half-way. If no answer arrives, the server may still have committed:
	// report that as unknown instead of claiming a rollback.
	cctx, ccancel := context.WithTimeout(context.Background(), a.timeout+20*time.Second)
	defer ccancel()
	cr, err := q.Run(cctx, "COMMIT", 0)
	if err != nil {
		var pe *pgadmin.Error
		if errors.As(err, &pe) && pe.Kind == pgadmin.ErrSQL {
			// The server answered with an error, so the transaction did not commit.
			rollback()
			return "", err
		}
		return "", errf("COMMIT_UNKNOWN",
			"the change may or may not have been applied: check the data with `pgadmin-cli query` before running anything again",
			"no answer to COMMIT (%v); outcome unknown", err)
	}
	if strings.TrimSpace(cr.Tag) != "COMMIT" {
		return "", errf("SQL_ERROR", "nothing was changed", "transaction was not committed (server answered %q)", cr.Tag)
	}
	return tag, nil
}

// askPassphrase asks for the write passphrase until it is right or the lockout
// triggers. Every check and counter update re-reads guard.json under its file
// lock, so concurrent commands cannot undo each other's changes (e.g. a lock).
// An empty answer or Ctrl-C aborts without counting as a failed attempt.
func (a *App) askPassphrase(ctx context.Context, t *tty.TTY, prompt string, plan *Plan) error {
	for {
		g, err := a.st.LoadGuard()
		if err != nil {
			return errf("STATE", "", "%v", err)
		}
		if !g.Initialized() {
			return errf("GUARD_NOT_INITIALIZED", "run `pgadmin-cli guard init` in a terminal", "write guard is not initialized")
		}
		if locked, d := g.LockedOut(); locked {
			if plan != nil {
				_ = a.st.Remove(a.st.PlanFile(plan.ID))
			}
			return errf("PASSPHRASE_LOCKED", fmt.Sprintf("wait %s and create a new plan", d.Round(time.Second)), "too many wrong passphrases; writes are locked")
		}
		pw, err := t.Password(ctx, prompt)
		if errors.Is(err, tty.ErrCanceled) {
			return errf("CONFIRM_REJECTED", "nothing was executed", "passphrase entry canceled")
		}
		if err != nil {
			return errf("TTY_REQUIRED", "", "read passphrase: %v", err)
		}
		if pw == "" {
			return errf("CONFIRM_REJECTED", "nothing was executed", "no passphrase entered")
		}
		var ok, lockedOut, locked bool
		left := 0
		if _, err := a.st.UpdateGuard(func(cur *state.Guard) error {
			if lo, _ := cur.LockedOut(); lo {
				lockedOut = true
				return nil
			}
			if ok = cur.Verify(pw); ok {
				cur.RecordSuccess()
				return nil
			}
			locked = cur.RecordFailure()
			left = state.MaxPassFailures - cur.Failures
			return nil
		}); err != nil {
			return errf("STATE", "", "%v", err)
		}
		if ok {
			return nil
		}
		if lockedOut {
			continue // another process triggered the lockout meanwhile; report it above
		}
		ev := map[string]any{"locked": locked}
		if plan != nil {
			ev["plan"] = plan.ID
		}
		a.audit("passphrase_failed", ev)
		if locked {
			continue
		}
		t.Printf("wrong passphrase (%d attempt(s) left)\n", left)
	}
}

// validatePlan rejects stored plans whose bookkeeping fields are out of range.
// Plan files live in a user-writable directory, so nothing in them is trusted
// beyond the SQL and the target, which are re-analysed and re-previewed anyway.
func validatePlan(p *Plan) error {
	now := time.Now()
	switch {
	case p.CreatedAt.IsZero() || p.CreatedAt.After(now.Add(time.Minute)):
		return fmt.Errorf("creation time %s is invalid", p.CreatedAt.Format(time.RFC3339))
	case p.ExpiresAt.Sub(p.CreatedAt) > planTTL:
		return fmt.Errorf("lifetime exceeds %s", planTTL)
	case p.MaxRows < 1 || p.MaxRows > maxMaxRows:
		return fmt.Errorf("max_rows %d is outside 1..%d", p.MaxRows, maxMaxRows)
	case p.PreviewRows < 0 || p.PreviewRows > 1000:
		return fmt.Errorf("preview_rows %d is outside 0..1000", p.PreviewRows)
	}
	return nil
}

func cmdApprove(a *App, ctx context.Context) error {
	if len(a.p.args) != 1 {
		return usageErr("approve", "expected exactly one plan id")
	}
	plan, err := a.loadPlan(a.p.args[0])
	if err != nil {
		return err
	}
	t, err := tty.Open()
	if err != nil {
		return errf("TTY_REQUIRED", "approval must be typed by a human in an interactive terminal", "approve needs an interactive terminal")
	}
	defer t.Close()
	if err := validatePlan(plan); err != nil {
		_ = a.st.Remove(a.st.PlanFile(plan.ID))
		a.audit("plan_invalid", map[string]any{"plan": plan.ID, "error": err.Error()})
		return errf("PLAN_INVALID", "re-run `pgadmin-cli exec` to create a new plan", "plan %s was discarded: %v", plan.ID, err)
	}
	if time.Now().After(plan.ExpiresAt) {
		_ = a.st.Remove(a.st.PlanFile(plan.ID))
		return errf("PLAN_EXPIRED", "re-run `pgadmin-cli exec` to create a new plan", "plan %s expired at %s", plan.ID, plan.ExpiresAt.Local().Format(time.DateTime))
	}
	an, err := sqlguard.Analyze(plan.SQL)
	if err != nil || an.Code != "" || (an.Class != sqlguard.ClassDML && an.Class != sqlguard.ClassDDL) {
		_ = a.st.Remove(a.st.PlanFile(plan.ID))
		return errf("PLAN_DRIFT", "", "stored plan no longer passes the SQL guard")
	}
	a.p.flags["db"], a.p.set["db"] = plan.Target, true

	// Re-run the dry run: the human sees current data, and drift is caught before asking.
	var p *preview
	err = a.withQT(ctx, func(c *pgadmin.Client, tg *target, q *pgadmin.QueryTool) error {
		if err := a.checkWritable(tg.Label); err != nil {
			return err
		}
		qc, cancel := a.qctx(ctx)
		defer cancel()
		var err error
		p, err = a.dryRun(qc, q, an, tg, plan.MaxRows, plan.PreviewRows)
		return err
	})
	if err != nil {
		return err
	}
	if p.rows != plan.Rows || p.fingerprint != plan.Fingerprint {
		_ = a.st.Remove(a.st.PlanFile(plan.ID))
		a.audit("drift", map[string]any{"plan": plan.ID, "target": plan.Target, "planned_rows": plan.Rows, "current_rows": p.rows})
		return errf("PLAN_DRIFT", "re-run `pgadmin-cli exec` to create a new plan with a fresh preview",
			"data changed since plan %s was created (planned %d rows, now %d); plan discarded", plan.ID, plan.Rows, p.rows)
	}
	if p.rows > plan.MaxRows {
		_ = a.st.Remove(a.st.PlanFile(plan.ID))
		return errf("ROW_LIMIT_EXCEEDED", "re-run `pgadmin-cli exec` with a narrower WHERE clause",
			"statement would affect %d rows, more than the plan's limit of %d", p.rows, plan.MaxRows)
	}
	// What the human confirms comes from the fresh analysis and dry run, never
	// from the stored plan: risk level, kind and objects decide the confirmation word.
	plan.Kind, plan.Class, plan.Objects, plan.Risk = an.Kind, string(an.Class), an.Targets, p.risk
	fmt.Fprint(a.Stdout, p.render(plan, plan.MaxRows))
	return a.confirmAndCommit(ctx, t, plan, an, true)
}
