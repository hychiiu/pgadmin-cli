// Package sqlguard classifies SQL with the real PostgreSQL parser (libpg_query)
// and builds the helper statements used for read-only enforcement and previews.
package sqlguard

import (
	"fmt"
	"sort"
	"strings"
	"unicode"

	pg "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type Class string

const (
	ClassRead      Class = "READ"
	ClassDML       Class = "DML"
	ClassDDL       Class = "DDL"
	ClassForbidden Class = "FORBIDDEN"
)

// Violation codes returned in Analysis.Code.
const (
	CodeEmpty      = "EMPTY_SQL"
	CodeSyntax     = "SQL_SYNTAX"
	CodeMulti      = "MULTI_STATEMENT"
	CodeForbidden  = "FORBIDDEN_STATEMENT"
	CodeNoWhere    = "NO_WHERE"
	CodeDangerFunc = "FORBIDDEN_FUNCTION"
)

type Analysis struct {
	SQL     string // original statement text (trimmed, trailing semicolon removed)
	Class   Class
	Kind    string   // e.g. "SELECT", "UPDATE", "DROP TABLE"
	Targets []string // relations written by the statement, as written (schema.name)
	Code    string   // non-empty when the statement is rejected outright
	Reason  string
	// MinServer is the lowest server_version_num that understands the statement
	// (0 = any supported version). The parser knows PostgreSQL 17 syntax, so newer
	// constructs are detected here and refused before they reach an older server.
	MinServer  int
	MinFeature string // the construct that requires MinServer, e.g. "MERGE"
	tree       *pg.ParseResult
	base       int // byte offset of SQL within the parsed text; parse locations minus base index into SQL
}

func (a *Analysis) Stmt() *pg.Node { return a.tree.Stmts[0].Stmt }

// Functions with side effects outside the transaction or on the server itself.
var dangerousFuncs = map[string]bool{
	"pg_terminate_backend": true, "pg_cancel_backend": true, "pg_reload_conf": true,
	"pg_rotate_logfile": true, "pg_read_file": true, "pg_read_binary_file": true,
	"pg_ls_dir": true, "pg_stat_file": true, "pg_ls_logdir": true, "pg_ls_waldir": true,
	"pg_ls_tmpdir": true, "pg_ls_archive_statusdir": true,
	"lo_import": true, "lo_export": true, "lo_unlink": true, "lo_create": true, "lo_creat": true,
	"lo_from_bytea": true, "lo_put": true, "lo_truncate": true, "lowrite": true,
	"dblink": true, "dblink_exec": true, "dblink_connect": true, "dblink_connect_u": true,
	"dblink_send_query": true, "dblink_open": true,
	"set_config": true, "pg_switch_wal": true, "pg_create_restore_point": true, "pg_promote": true,
	"pg_logical_emit_message": true, "pg_file_write": true, "pg_file_unlink": true,
	"pg_file_rename": true, "pg_file_sync": true, "pg_backup_start": true, "pg_start_backup": true,
	"pg_backup_stop": true, "pg_stop_backup": true, "pg_create_logical_replication_slot": true,
	"pg_create_physical_replication_slot": true, "pg_drop_replication_slot": true,
	"pg_replication_origin_create": true, "pg_replication_origin_drop": true,
	"pg_advisory_lock": true, "pg_advisory_xact_lock": true, "pg_advisory_lock_shared": true,
	"pg_try_advisory_lock": true, "pg_try_advisory_xact_lock": true,
	"pg_wal_replay_pause": true, "pg_wal_replay_resume": true, "pg_log_backend_memory_contexts": true,
	// Session-level advisory locks outlive the rollback: pgAdmin keeps the connection open.
	"pg_try_advisory_lock_shared": true, "pg_advisory_xact_lock_shared": true, "pg_try_advisory_xact_lock_shared": true,
	// Statistics resets are not transactional.
	"pg_stat_reset": true, "pg_stat_reset_shared": true, "pg_stat_reset_single_table_counters": true,
	"pg_stat_reset_single_function_counters": true, "pg_stat_reset_slru": true,
	"pg_stat_reset_replication_slot": true, "pg_stat_reset_subscription_stats": true,
	// Consuming or moving replication slots/origins cannot be undone.
	"pg_logical_slot_get_changes": true, "pg_logical_slot_get_binary_changes": true,
	"pg_replication_slot_advance": true, "pg_copy_logical_replication_slot": true,
	"pg_copy_physical_replication_slot": true, "pg_replication_origin_advance": true,
	"pg_replication_origin_session_setup": true, "pg_replication_origin_session_reset": true,
	"pg_replication_origin_xact_setup": true,
	// Remaining dblink entry points that act on a remote session.
	"dblink_disconnect": true, "dblink_fetch": true, "dblink_close": true,
	"dblink_get_result": true, "dblink_cancel_query": true,
}

// DDL statements that are allowed through exec (all transactional in PG 14).
var ddlKinds = map[string]string{
	"CreateStmt": "CREATE TABLE", "AlterTableStmt": "ALTER", "DropStmt": "DROP",
	"TruncateStmt": "TRUNCATE", "IndexStmt": "CREATE INDEX", "GrantStmt": "GRANT/REVOKE",
	"CommentStmt": "COMMENT", "CreateSeqStmt": "CREATE SEQUENCE", "AlterSeqStmt": "ALTER SEQUENCE",
	"ViewStmt": "CREATE VIEW", "CreateFunctionStmt": "CREATE FUNCTION", "AlterFunctionStmt": "ALTER FUNCTION",
	"RenameStmt": "RENAME", "CreateSchemaStmt": "CREATE SCHEMA", "CreateTableAsStmt": "CREATE TABLE AS",
	"RefreshMatViewStmt": "REFRESH MATERIALIZED VIEW", "CreateTrigStmt": "CREATE TRIGGER",
	"AlterObjectSchemaStmt": "ALTER SET SCHEMA", "AlterOwnerStmt": "ALTER OWNER",
	"CreateEnumStmt": "CREATE TYPE", "AlterEnumStmt": "ALTER TYPE", "CompositeTypeStmt": "CREATE TYPE",
	"CreateDomainStmt": "CREATE DOMAIN", "AlterDomainStmt": "ALTER DOMAIN", "DefineStmt": "CREATE",
	"CreatePolicyStmt": "CREATE POLICY", "AlterPolicyStmt": "ALTER POLICY", "RuleStmt": "CREATE RULE",
	"CreateExtensionStmt": "CREATE EXTENSION", "AlterDefaultPrivilegesStmt": "ALTER DEFAULT PRIVILEGES",
	"CreateStatsStmt": "CREATE STATISTICS", "AlterTableMoveAllStmt": "ALTER TABLE ALL",
	"CreateCastStmt": "CREATE CAST", "CreateRangeStmt": "CREATE TYPE",
}

var dmlKinds = map[string]string{
	"InsertStmt": "INSERT", "UpdateStmt": "UPDATE", "DeleteStmt": "DELETE", "MergeStmt": "MERGE",
}

// Analyze parses sql, requires exactly one statement and classifies it.
func Analyze(sql string) (*Analysis, error) {
	trimmed := strings.TrimSpace(sql)
	tree, err := pgquery.Parse(trimmed)
	if err != nil {
		return &Analysis{SQL: trimmed, Class: ClassForbidden, Code: CodeSyntax, Reason: err.Error()}, nil
	}
	if len(tree.Stmts) == 0 {
		return &Analysis{SQL: trimmed, Class: ClassForbidden, Code: CodeEmpty, Reason: "no SQL statement given"}, nil
	}
	if len(tree.Stmts) > 1 {
		return &Analysis{SQL: trimmed, Class: ClassForbidden, Code: CodeMulti,
			Reason: fmt.Sprintf("%d statements given; exactly one statement per call is allowed", len(tree.Stmts))}, nil
	}
	raw := tree.Stmts[0]
	text, base := stmtText(trimmed, raw)
	a := &Analysis{SQL: text, tree: tree, base: base}
	classify(a, raw.Stmt)
	a.MinServer, a.MinFeature = minServerVersion(raw.Stmt)
	if a.Code == "" {
		if fn := findDangerousFunc(raw.Stmt); fn != "" {
			a.Code, a.Reason = CodeDangerFunc, fmt.Sprintf("function %s() has side effects outside the transaction and is not allowed", fn)
		}
	}
	if a.Code != "" && a.Class == "" {
		a.Class = ClassForbidden
	}
	return a, nil
}

// stmtText returns the statement text (trimmed, trailing semicolon removed) and
// its byte offset within all, so parse-tree locations can be mapped onto it.
func stmtText(all string, raw *pg.RawStmt) (string, int) {
	start := int(raw.StmtLocation)
	end := len(all)
	if raw.StmtLen > 0 {
		end = start + int(raw.StmtLen)
	}
	if start < 0 || start > len(all) || end > len(all) || start > end {
		return strings.TrimSuffix(all, ";"), 0
	}
	seg := all[start:end]
	trimmed := strings.TrimLeftFunc(seg, unicode.IsSpace)
	base := start + len(seg) - len(trimmed)
	return strings.TrimRightFunc(strings.TrimSuffix(strings.TrimRightFunc(trimmed, unicode.IsSpace), ";"), unicode.IsSpace), base
}

func nodeName(n *pg.Node) string {
	if n == nil || n.Node == nil {
		return ""
	}
	return string(n.ProtoReflect().WhichOneof(n.ProtoReflect().Descriptor().Oneofs().ByName("node")).Message().Name())
}

func classify(a *Analysis, n *pg.Node) {
	name := nodeName(n)
	switch name {
	case "SelectStmt":
		s := n.GetSelectStmt()
		if s.IntoClause != nil {
			a.Class, a.Kind = ClassDDL, "SELECT INTO"
			a.Targets = []string{rangeVarName(s.IntoClause.Rel)}
			return
		}
		if containsWrite(n) {
			a.Class, a.Kind = ClassDML, "WITH ... DML"
			a.Code, a.Reason = CodeForbidden, "data-modifying statements inside WITH/SELECT are not supported; run the INSERT/UPDATE/DELETE as a top-level statement"
			return
		}
		a.Class, a.Kind = ClassRead, "SELECT"
		if len(s.LockingClause) > 0 || hasLocking(n) {
			a.Kind = "SELECT FOR UPDATE/SHARE"
			a.Code, a.Reason = CodeForbidden, "row locking clauses (FOR UPDATE/SHARE) are not allowed"
		}
		return
	case "ExplainStmt":
		e := n.GetExplainStmt()
		analyze := false
		for _, o := range e.Options {
			if d := o.GetDefElem(); d != nil && strings.EqualFold(d.Defname, "analyze") {
				analyze = defElemTrue(d)
			}
		}
		inner := &Analysis{}
		classify(inner, e.Query)
		a.Class, a.Kind = ClassRead, "EXPLAIN"
		if analyze && (inner.Class != ClassRead || inner.Code != "") {
			a.Class = ClassForbidden
			a.Code, a.Reason = CodeForbidden, "EXPLAIN ANALYZE executes the statement; it is only allowed for read-only queries (use EXPLAIN without ANALYZE)"
		}
		return
	case "VariableShowStmt":
		a.Class, a.Kind = ClassRead, "SHOW"
		return
	}
	if k, ok := dmlKinds[name]; ok {
		a.Class, a.Kind = ClassDML, k
		switch name {
		case "UpdateStmt":
			u := n.GetUpdateStmt()
			a.Targets = []string{rangeVarName(u.Relation)}
			if u.WhereClause == nil || isConstantExpr(u.WhereClause) {
				a.Code, a.Reason = CodeNoWhere, "UPDATE without a (non-constant) WHERE clause is not allowed"
			}
		case "DeleteStmt":
			d := n.GetDeleteStmt()
			a.Targets = []string{rangeVarName(d.Relation)}
			if d.WhereClause == nil || isConstantExpr(d.WhereClause) {
				a.Code, a.Reason = CodeNoWhere, "DELETE without a (non-constant) WHERE clause is not allowed; use TRUNCATE (DDL, high risk) if you really mean it"
			}
		case "InsertStmt":
			a.Targets = []string{rangeVarName(n.GetInsertStmt().Relation)}
		case "MergeStmt":
			a.Targets = []string{rangeVarName(n.GetMergeStmt().Relation)}
		}
		if a.Code == "" && nestedWriteCount(n) > 1 {
			a.Code, a.Reason = CodeForbidden, "data-modifying CTEs combined with another write are not supported; split into separate statements"
		}
		return
	}
	if k, ok := ddlKinds[name]; ok {
		a.Class, a.Kind = ClassDDL, k
		ddlDetails(a, n, name)
		return
	}
	a.Class, a.Kind = ClassForbidden, forbiddenKind(name)
	a.Code = CodeForbidden
	a.Reason = fmt.Sprintf("%s is not allowed through pgadmin-cli", a.Kind)
}

func forbiddenKind(name string) string {
	m := map[string]string{
		"TransactionStmt": "transaction control (BEGIN/COMMIT/ROLLBACK/SAVEPOINT; transactions are managed by pgadmin-cli)",
		"VariableSetStmt": "SET / SET ROLE / RESET", "AlterSystemStmt": "ALTER SYSTEM",
		"DropdbStmt": "DROP DATABASE", "CreatedbStmt": "CREATE DATABASE", "AlterDatabaseStmt": "ALTER DATABASE",
		"AlterDatabaseSetStmt": "ALTER DATABASE SET", "CreateRoleStmt": "CREATE ROLE/USER",
		"AlterRoleStmt": "ALTER ROLE/USER", "AlterRoleSetStmt": "ALTER ROLE SET", "DropRoleStmt": "DROP ROLE/USER",
		"GrantRoleStmt": "GRANT/REVOKE role membership", "CopyStmt": "COPY", "DoStmt": "DO block",
		"CallStmt": "CALL", "VacuumStmt": "VACUUM/ANALYZE", "ClusterStmt": "CLUSTER", "ReindexStmt": "REINDEX",
		"CheckPointStmt": "CHECKPOINT", "ListenStmt": "LISTEN", "NotifyStmt": "NOTIFY", "UnlistenStmt": "UNLISTEN",
		"LoadStmt": "LOAD", "DiscardStmt": "DISCARD", "LockStmt": "LOCK", "PrepareStmt": "PREPARE",
		"ExecuteStmt": "EXECUTE", "DeallocateStmt": "DEALLOCATE", "DeclareCursorStmt": "DECLARE CURSOR",
		"FetchStmt": "FETCH/MOVE", "ClosePortalStmt": "CLOSE", "ReassignOwnedStmt": "REASSIGN OWNED",
		"DropOwnedStmt": "DROP OWNED", "CreateTableSpaceStmt": "CREATE TABLESPACE", "DropTableSpaceStmt": "DROP TABLESPACE",
		"CreateUserMappingStmt": "CREATE USER MAPPING", "AlterUserMappingStmt": "ALTER USER MAPPING",
		"CreateSubscriptionStmt": "CREATE SUBSCRIPTION", "CreateEventTrigStmt": "CREATE EVENT TRIGGER",
		"ConstraintsSetStmt": "SET CONSTRAINTS", "VariableShowStmt": "SHOW",
	}
	if k, ok := m[name]; ok {
		return k
	}
	return strings.TrimSuffix(name, "Stmt") + " statement"
}

func ddlDetails(a *Analysis, n *pg.Node, name string) {
	switch name {
	case "DropStmt":
		d := n.GetDropStmt()
		obj := strings.TrimPrefix(d.RemoveType.String(), "OBJECT_")
		a.Kind = "DROP " + strings.ReplaceAll(obj, "_", " ")
		if d.Concurrent {
			a.Class, a.Code, a.Reason = ClassForbidden, CodeForbidden, "DROP INDEX CONCURRENTLY cannot run inside a transaction and cannot be previewed"
		}
		for _, o := range d.Objects {
			if l := o.GetList(); l != nil {
				var parts []string
				for _, it := range l.Items {
					if s := it.GetString_(); s != nil {
						parts = append(parts, s.Sval)
					}
				}
				a.Targets = append(a.Targets, QualifiedName(parts...))
			} else if s := o.GetString_(); s != nil {
				a.Targets = append(a.Targets, QualifiedName(s.Sval))
			}
		}
	case "TruncateStmt":
		for _, r := range n.GetTruncateStmt().Relations {
			a.Targets = append(a.Targets, rangeVarName(r.GetRangeVar()))
		}
	case "AlterTableStmt":
		at := n.GetAlterTableStmt()
		a.Kind = "ALTER " + strings.ReplaceAll(strings.TrimPrefix(at.Objtype.String(), "OBJECT_"), "_", " ")
		a.Targets = []string{rangeVarName(at.Relation)}
	case "IndexStmt":
		ix := n.GetIndexStmt()
		if ix.Concurrent {
			a.Class, a.Code, a.Reason = ClassForbidden, CodeForbidden, "CREATE INDEX CONCURRENTLY cannot run inside a transaction and cannot be previewed"
		}
		a.Targets = []string{rangeVarName(ix.Relation)}
	case "CreateStmt":
		a.Targets = []string{rangeVarName(n.GetCreateStmt().Relation)}
	case "RenameStmt":
		r := n.GetRenameStmt()
		a.Kind = "ALTER " + strings.ReplaceAll(strings.TrimPrefix(r.RenameType.String(), "OBJECT_"), "_", " ") + " RENAME"
		if r.Relation != nil {
			a.Targets = []string{rangeVarName(r.Relation)}
		}
	case "CreateTrigStmt":
		a.Targets = []string{rangeVarName(n.GetCreateTrigStmt().Relation)}
	case "CreateTableAsStmt":
		c := n.GetCreateTableAsStmt()
		if c.Into != nil {
			a.Targets = []string{rangeVarName(c.Into.Rel)}
		}
	case "ViewStmt":
		a.Targets = []string{rangeVarName(n.GetViewStmt().View)}
	case "RefreshMatViewStmt":
		a.Targets = []string{rangeVarName(n.GetRefreshMatViewStmt().Relation)}
	case "GrantStmt":
		g := n.GetGrantStmt()
		if !g.IsGrant {
			a.Kind = "REVOKE"
		} else {
			a.Kind = "GRANT"
		}
	}
}

func rangeVarName(r *pg.RangeVar) string {
	if r == nil {
		return ""
	}
	if r.Schemaname != "" {
		return QualifiedName(r.Schemaname, r.Relname)
	}
	return QualifiedName(r.Relname)
}

// QualifiedName joins name parts with dots, double-quoting parts that would not
// survive as plain identifiers (upper case, spaces, dots, ...). The result is
// unambiguous and is turned back into parts by splitQualified.
func QualifiedName(parts ...string) string {
	q := make([]string, len(parts))
	for i, p := range parts {
		if plainIdent(p) {
			q[i] = p
		} else {
			q[i] = QuoteIdent(p)
		}
	}
	return strings.Join(q, ".")
}

func plainIdent(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r == '_':
		case i > 0 && (r >= '0' && r <= '9' || r == '$'):
		default:
			return false
		}
	}
	return true
}

func defElemTrue(d *pg.DefElem) bool {
	if d.Arg == nil {
		return true
	}
	if s := d.Arg.GetString_(); s != nil {
		v := strings.ToLower(s.Sval)
		return v == "true" || v == "on" || v == "1"
	}
	if b := d.Arg.GetBoolean(); b != nil {
		return b.Boolval
	}
	if c := d.Arg.GetAConst(); c != nil {
		if b := c.GetBoolval(); b != nil {
			return b.Boolval
		}
		if i := c.GetIval(); i != nil {
			return i.Ival != 0
		}
		if s := c.GetSval(); s != nil {
			v := strings.ToLower(s.Sval)
			return v == "true" || v == "on" || v == "1"
		}
	}
	if i := d.Arg.GetInteger(); i != nil {
		return i.Ival != 0
	}
	return true
}

// walk visits every protobuf message in the tree.
func walk(m protoreflect.Message, fn func(protoreflect.Message)) {
	if m == nil || !m.IsValid() {
		return
	}
	fn(m)
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		switch {
		case fd.IsList() && fd.Message() != nil:
			l := v.List()
			for i := 0; i < l.Len(); i++ {
				walk(l.Get(i).Message(), fn)
			}
		case fd.IsMap():
		case fd.Message() != nil:
			walk(v.Message(), fn)
		}
		return true
	})
}

func msgName(m protoreflect.Message) string { return string(m.Descriptor().Name()) }

func containsWrite(n *pg.Node) bool { return nestedWriteCount(n) > 0 }

func nestedWriteCount(n *pg.Node) int {
	c := 0
	walk(n.ProtoReflect(), func(m protoreflect.Message) {
		if _, ok := dmlKinds[msgName(m)]; ok {
			c++
		}
	})
	return c
}

func hasLocking(n *pg.Node) bool {
	found := false
	walk(n.ProtoReflect(), func(m protoreflect.Message) {
		if msgName(m) == "LockingClause" {
			found = true
		}
	})
	return found
}

func isConstantExpr(n *pg.Node) bool {
	constant := true
	walk(n.ProtoReflect(), func(m protoreflect.Message) {
		switch msgName(m) {
		case "ColumnRef", "SubLink", "FuncCall", "ParamRef":
			constant = false
		}
	})
	return constant
}

func findDangerousFunc(n *pg.Node) string {
	var hits []string
	walk(n.ProtoReflect(), func(m protoreflect.Message) {
		if msgName(m) != "FuncCall" {
			return
		}
		fc, ok := m.Interface().(*pg.FuncCall)
		if !ok || len(fc.Funcname) == 0 {
			return
		}
		last := fc.Funcname[len(fc.Funcname)-1].GetString_()
		if last != nil && dangerousFuncs[strings.ToLower(last.Sval)] {
			hits = append(hits, strings.ToLower(last.Sval))
		}
	})
	sort.Strings(hits)
	if len(hits) > 0 {
		return hits[0]
	}
	return ""
}

// Constructs the PostgreSQL 17 parser accepts but older servers do not, keyed by
// parse-tree node name. Detected before execution so the user gets a clear error
// instead of a server syntax error. Purely lexical additions (e.g. 1_000 numeric
// literals, PG16) leave no trace in the tree and are still reported by the server.
var nodeMinVersion = map[string]struct {
	version int
	feature string
}{
	"MergeStmt":                 {150000, "MERGE"},
	"JsonObjectConstructor":     {160000, "JSON_OBJECT()"},
	"JsonArrayConstructor":      {160000, "JSON_ARRAY()"},
	"JsonArrayQueryConstructor": {160000, "JSON_ARRAY(query)"},
	"JsonObjectAgg":             {160000, "JSON_OBJECTAGG()"},
	"JsonArrayAgg":              {160000, "JSON_ARRAYAGG()"},
	"JsonIsPredicate":           {160000, "IS JSON"},
	"JsonTable":                 {170000, "JSON_TABLE()"},
	"JsonFuncExpr":              {170000, "JSON_QUERY()/JSON_VALUE()/JSON_EXISTS()"},
	"JsonParseExpr":             {170000, "JSON()"},
	"JsonScalarExpr":            {170000, "JSON_SCALAR()"},
	"JsonSerializeExpr":         {170000, "JSON_SERIALIZE()"},
}

// Options that only newer servers accept on EXPLAIN.
var explainOptionMinVersion = map[string]int{"generic_plan": 160000, "serialize": 170000, "memory": 170000}

// minServerVersion returns the highest minimum server version required by any
// construct in the statement, and the name of that construct.
func minServerVersion(n *pg.Node) (int, string) {
	best, feature := 0, ""
	need := func(v int, f string) {
		if v > best {
			best, feature = v, f
		}
	}
	walk(n.ProtoReflect(), func(m protoreflect.Message) {
		if r, ok := nodeMinVersion[msgName(m)]; ok {
			need(r.version, r.feature)
		}
		switch x := m.Interface().(type) {
		case *pg.MergeStmt:
			if len(x.ReturningList) > 0 {
				need(170000, "MERGE ... RETURNING")
			}
		case *pg.MergeWhenClause:
			if x.MatchKind == pg.MergeMatchKind_MERGE_WHEN_NOT_MATCHED_BY_SOURCE {
				need(170000, "MERGE ... WHEN NOT MATCHED BY SOURCE")
			}
		case *pg.IndexStmt:
			if x.NullsNotDistinct {
				need(150000, "NULLS NOT DISTINCT")
			}
		case *pg.Constraint:
			if x.NullsNotDistinct {
				need(150000, "NULLS NOT DISTINCT")
			}
		case *pg.AlterTableCmd:
			if x.Subtype == pg.AlterTableType_AT_SetAccessMethod {
				need(150000, "ALTER TABLE ... SET ACCESS METHOD")
			}
		case *pg.ExplainStmt:
			for _, o := range x.Options {
				if d := o.GetDefElem(); d != nil {
					if v, ok := explainOptionMinVersion[strings.ToLower(d.Defname)]; ok {
						need(v, "EXPLAIN ("+strings.ToUpper(d.Defname)+")")
					}
				}
			}
		}
	})
	return best, feature
}

// VersionString renders a server_version_num such as 150000 as "15".
func VersionString(num int) string {
	if num%10000 == 0 {
		return fmt.Sprint(num / 10000)
	}
	return fmt.Sprintf("%d.%d", num/10000, num%10000)
}
