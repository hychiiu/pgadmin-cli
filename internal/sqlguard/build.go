package sqlguard

import (
	"strings"

	pg "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/proto"
)

// CtidColumn is the synthetic column used to identify rows in previews.
const CtidColumn = "__pgcli_ctid"

func deparse(stmt *pg.Node) (string, error) {
	return pgquery.Deparse(&pg.ParseResult{Stmts: []*pg.RawStmt{{Stmt: stmt}}})
}

func (a *Analysis) cloneStmt() *pg.Node { return proto.Clone(a.Stmt()).(*pg.Node) }

// WithLimit caps a top-level SELECT at limit rows so pgAdmin never materialises
// a huge result set. Returns the original SQL when the statement can't be capped.
func (a *Analysis) WithLimit(limit int) string {
	if a.Class != ClassRead || a.Code != "" || a.tree == nil {
		return a.SQL
	}
	n := a.cloneStmt()
	s := n.GetSelectStmt()
	if s == nil {
		return a.SQL
	}
	if s.LimitOption == pg.LimitOption_LIMIT_OPTION_WITH_TIES {
		return a.SQL
	}
	if s.LimitCount != nil {
		c := s.LimitCount.GetAConst()
		if c == nil || c.GetIval() == nil || int(c.GetIval().Ival) <= limit {
			return a.SQL
		}
	}
	s.LimitCount = pg.MakeAConstIntNode(int64(limit), -1)
	s.LimitOption = pg.LimitOption_LIMIT_OPTION_COUNT
	out, err := deparse(n)
	if err != nil {
		return a.SQL
	}
	return out
}

func colRef(rel string, col string) *pg.Node {
	fields := []*pg.Node{pg.MakeStrNode(rel)}
	if col == "*" {
		fields = append(fields, pg.MakeAStarNode())
	} else {
		fields = append(fields, pg.MakeStrNode(col))
	}
	return pg.MakeColumnRefNode(fields, -1)
}

func ctidTarget(rel string) *pg.Node {
	cast := &pg.Node{Node: &pg.Node_TypeCast{TypeCast: &pg.TypeCast{
		Arg:      colRef(rel, "ctid"),
		TypeName: &pg.TypeName{Names: []*pg.Node{pg.MakeStrNode("text")}, Typemod: -1},
		Location: -1,
	}}}
	return pg.MakeResTargetNodeWithNameAndVal(CtidColumn, cast, -1)
}

func refName(r *pg.RangeVar) string {
	if r.Alias != nil && r.Alias.Aliasname != "" {
		return r.Alias.Aliasname
	}
	return r.Relname
}

// BeforeSQL returns a SELECT that yields the rows an UPDATE/DELETE will touch
// (ctid first, then all columns of the target table), or "" when not applicable.
func (a *Analysis) BeforeSQL() string {
	if a.Class != ClassDML || a.tree == nil {
		return ""
	}
	var rel *pg.RangeVar
	var where *pg.Node
	var from []*pg.Node
	var with *pg.WithClause
	n := a.cloneStmt()
	switch {
	case n.GetUpdateStmt() != nil:
		u := n.GetUpdateStmt()
		rel, where, from, with = u.Relation, u.WhereClause, u.FromClause, u.WithClause
	case n.GetDeleteStmt() != nil:
		d := n.GetDeleteStmt()
		rel, where, from, with = d.Relation, d.WhereClause, d.UsingClause, d.WithClause
	default:
		return ""
	}
	ref := refName(rel)
	sel := &pg.SelectStmt{
		TargetList:  []*pg.Node{ctidTarget(ref), pg.MakeResTargetNodeWithVal(colRef(ref, "*"), -1)},
		FromClause:  append([]*pg.Node{{Node: &pg.Node_RangeVar{RangeVar: rel}}}, from...),
		WhereClause: where,
		WithClause:  with,
		LimitOption: pg.LimitOption_LIMIT_OPTION_DEFAULT,
	}
	out, err := deparse(&pg.Node{Node: &pg.Node_SelectStmt{SelectStmt: sel}})
	if err != nil {
		return ""
	}
	return out
}

// DryRunSQL rewrites the DML so that it returns the rows it produced
// (UPDATE: new values, DELETE: removed rows with ctid, INSERT: inserted rows).
func (a *Analysis) DryRunSQL() string {
	if a.Class != ClassDML || a.tree == nil {
		return a.SQL
	}
	n := a.cloneStmt()
	switch {
	case n.GetUpdateStmt() != nil:
		u := n.GetUpdateStmt()
		u.ReturningList = []*pg.Node{pg.MakeResTargetNodeWithVal(colRef(refName(u.Relation), "*"), -1)}
	case n.GetDeleteStmt() != nil:
		d := n.GetDeleteStmt()
		ref := refName(d.Relation)
		d.ReturningList = []*pg.Node{ctidTarget(ref), pg.MakeResTargetNodeWithVal(colRef(ref, "*"), -1)}
	case n.GetInsertStmt() != nil:
		i := n.GetInsertStmt()
		ref := i.Relation.Relname
		if i.Relation.Alias != nil && i.Relation.Alias.Aliasname != "" {
			ref = i.Relation.Alias.Aliasname
		}
		i.ReturningList = []*pg.Node{pg.MakeResTargetNodeWithVal(colRef(ref, "*"), -1)}
	default:
		return a.SQL
	}
	out, err := deparse(n)
	if err != nil {
		return a.SQL
	}
	return out
}

// SetColumns lists the columns assigned by an UPDATE.
func (a *Analysis) SetColumns() []string {
	if a.tree == nil {
		return nil
	}
	u := a.Stmt().GetUpdateStmt()
	if u == nil {
		return nil
	}
	var cols []string
	for _, t := range u.TargetList {
		if r := t.GetResTarget(); r != nil && r.Name != "" {
			cols = append(cols, r.Name)
		}
	}
	return cols
}

// QuoteIdent quotes an identifier the way PostgreSQL's quote_ident does (always quoted).
func QuoteIdent(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

// QuoteLiteral produces a safe SQL string literal.
func QuoteLiteral(s string) string {
	if strings.Contains(s, `\`) {
		return `E'` + strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), `'`, `''`) + `'`
	}
	return `'` + strings.ReplaceAll(s, `'`, `''`) + `'`
}

// QualifiedLiteral turns a name built by QualifiedName (e.g. sales."My.Table")
// into a literal usable with to_regclass().
func QualifiedLiteral(name string) string {
	parts := splitQualified(name)
	q := make([]string, len(parts))
	for i, p := range parts {
		q[i] = QuoteIdent(p)
	}
	return QuoteLiteral(strings.Join(q, "."))
}

// splitQualified splits a QualifiedName on dots outside double quotes and
// unquotes the parts ("" inside quotes stands for one double quote).
func splitQualified(name string) []string {
	var parts []string
	var cur strings.Builder
	inQuotes := false
	for i := 0; i < len(name); i++ {
		ch := name[i]
		switch {
		case inQuotes && ch == '"' && i+1 < len(name) && name[i+1] == '"':
			cur.WriteByte('"')
			i++
		case ch == '"':
			inQuotes = !inQuotes
		case ch == '.' && !inQuotes:
			parts = append(parts, cur.String())
			cur.Reset()
		default:
			cur.WriteByte(ch)
		}
	}
	return append(parts, cur.String())
}

// ParseTableArg parses a user-supplied table reference such as `public.t`, `"My Table"` or `t`.
func ParseTableArg(s string) (string, error) {
	tree, err := pgquery.Parse("SELECT 1 FROM " + s)
	if err != nil {
		return "", err
	}
	if len(tree.Stmts) != 1 {
		return "", errBadTable
	}
	sel := tree.Stmts[0].Stmt.GetSelectStmt()
	if sel == nil || len(sel.FromClause) != 1 || sel.FromClause[0].GetRangeVar() == nil {
		return "", errBadTable
	}
	return rangeVarName(sel.FromClause[0].GetRangeVar()), nil
}

type tableErr struct{}

func (tableErr) Error() string { return "not a table reference" }

var errBadTable = tableErr{}
