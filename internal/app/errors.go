package app

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"pgadmin-cli/internal/pgadmin"
	"pgadmin-cli/internal/sqlguard"
)

const (
	ExitOK       = 0
	ExitUsage    = 1
	ExitAuth     = 2
	ExitSQL      = 3
	ExitGuard    = 4
	ExitConnect  = 5
	ExitTimeout  = 6
	ExitUnknown  = 7 // a COMMIT was sent but its outcome is unknown: never retry blindly
	ExitInternal = 1
)

var exitByCode = map[string]int{
	"USAGE": ExitUsage, "CONFIG": ExitUsage, "NOT_FOUND": ExitUsage, "USE_QUERY": ExitUsage, "STATE": ExitUsage,
	"NOT_LOGGED_IN": ExitAuth, "AUTH_EXPIRED": ExitAuth, "LOGIN_FAILED": ExitAuth, "LOGIN_SKIPPED": ExitAuth,
	"SQL_ERROR": ExitSQL, sqlguard.CodeSyntax: ExitSQL, "UNSUPPORTED_SYNTAX": ExitSQL, sqlguard.CodeEmpty: ExitUsage,
	"READ_ONLY_VIOLATION": ExitGuard, sqlguard.CodeForbidden: ExitGuard, sqlguard.CodeDangerFunc: ExitGuard,
	sqlguard.CodeMulti: ExitGuard, sqlguard.CodeNoWhere: ExitGuard, "ROW_LIMIT_EXCEEDED": ExitGuard,
	"CONFIRM_REQUIRED": ExitGuard, "DB_LOCKED": ExitGuard, "GUARD_NOT_INITIALIZED": ExitGuard,
	"TTY_REQUIRED": ExitGuard, "PLAN_EXPIRED": ExitGuard, "PLAN_DRIFT": ExitGuard, "PASSPHRASE_LOCKED": ExitGuard,
	"PASSPHRASE_WRONG": ExitGuard, "CONFIRM_REJECTED": ExitGuard, "PLAN_NOT_FOUND": ExitGuard, "PLAN_INVALID": ExitGuard,
	"PGADMIN_UNREACHABLE": ExitConnect, "PGADMIN_PROTOCOL": ExitConnect, "DB_PASSWORD_REQUIRED": ExitConnect,
	"DB_CONNECT_FAILED": ExitConnect, "SESSION_BUSY": ExitConnect,
	"QUERY_TIMEOUT": ExitTimeout, "LOCK_TIMEOUT": ExitTimeout, "INTERRUPTED": ExitTimeout,
	"COMMIT_UNKNOWN": ExitUnknown,
}

// CLIError is the single error type surfaced to the user: a stable code, a message and a recovery hint.
type CLIError struct {
	Code   string
	Msg    string
	Detail string
	Hint   string
}

func (e *CLIError) Error() string { return e.Code + ": " + e.Msg }

func (e *CLIError) Exit() int {
	if c, ok := exitByCode[e.Code]; ok {
		return c
	}
	return ExitInternal
}

func errf(code, hint, format string, a ...any) *CLIError {
	return &CLIError{Code: code, Msg: fmt.Sprintf(format, a...), Hint: hint}
}

func usageErr(cmd, format string, a ...any) *CLIError {
	h := "run `pgadmin-cli help`"
	if cmd != "" {
		h = "run `pgadmin-cli help " + cmd + "`"
	}
	return errf("USAGE", h, format, a...)
}

// fromPgAdmin maps client errors onto CLI error codes and recovery hints.
func fromPgAdmin(err error) *CLIError {
	var ce *CLIError
	if errors.As(err, &ce) {
		return ce
	}
	var pe *pgadmin.Error
	if !errors.As(err, &pe) {
		return &CLIError{Code: "INTERNAL", Msg: err.Error()}
	}
	switch pe.Kind {
	case pgadmin.ErrAuth:
		return &CLIError{Code: "AUTH_EXPIRED", Msg: pe.Msg, Hint: "run `pgadmin-cli auth login` (or set PGADMIN_EMAIL/PGADMIN_PASSWORD for automatic re-login)"}
	case pgadmin.ErrLoginFailed:
		return &CLIError{Code: "LOGIN_FAILED", Msg: pe.Msg, Hint: "check the email/password; do NOT retry blindly - pgAdmin locks the account after repeated failures"}
	case pgadmin.ErrNetwork:
		return &CLIError{Code: "PGADMIN_UNREACHABLE", Msg: pe.Msg, Hint: "check the URL (`pgadmin-cli auth status`), VPN/proxy (--no-proxy) and TLS (--insecure for self-signed certificates)"}
	case pgadmin.ErrProtocol:
		return &CLIError{Code: "PGADMIN_PROTOCOL", Msg: pe.Msg, Hint: "make sure the URL points at pgAdmin 4 (8.x) in server mode"}
	case pgadmin.ErrNeedPassword:
		return &CLIError{Code: "DB_PASSWORD_REQUIRED", Msg: pe.Msg, Hint: "run the command once in a terminal to type it, or set PGADMIN_DB_PASSWORD (pgAdmin keeps the connection for the rest of the login session)"}
	case pgadmin.ErrConnect:
		return &CLIError{Code: "DB_CONNECT_FAILED", Msg: pe.Msg, Hint: "check the database password / server status in pgAdmin"}
	case pgadmin.ErrTransLost:
		return &CLIError{Code: "SESSION_BUSY", Msg: pe.Msg, Hint: "do not use the same pgAdmin login in a browser Query Tool and pgadmin-cli at the same moment; retry"}
	case pgadmin.ErrTimeout:
		return &CLIError{Code: "QUERY_TIMEOUT", Msg: pe.Msg, Hint: "narrow the query (WHERE/LIMIT) or raise --timeout"}
	case pgadmin.ErrSQL:
		e := &CLIError{Code: "SQL_ERROR", Msg: pe.Msg, Detail: pe.Detail}
		if pe.SQLState != "" {
			e.Msg = fmt.Sprintf("%s (SQLSTATE %s)", pe.Msg, pe.SQLState)
		}
		switch pe.SQLState {
		case "25006":
			e.Code, e.Hint = "READ_ONLY_VIOLATION", "this statement writes data; use `pgadmin-cli exec` (preview + human approval)"
		case "57014":
			e.Code, e.Hint = "QUERY_TIMEOUT", "narrow the query (WHERE/LIMIT) or raise --timeout"
		case "55P03":
			e.Code, e.Hint = "LOCK_TIMEOUT", "the rows/table are locked by another session; retry later"
		case "42P01", "42703", "42883":
			e.Hint = "check names with `pgadmin-cli tables` / `pgadmin-cli describe <table>`"
		case "42501":
			e.Hint = "the database user registered in pgAdmin lacks this privilege"
		}
		return e
	}
	return &CLIError{Code: "INTERNAL", Msg: pe.Msg}
}

func printErr(w io.Writer, e *CLIError) {
	fmt.Fprintf(w, "error[%s]: %s\n", e.Code, e.Msg)
	if e.Detail != "" {
		for _, l := range strings.Split(e.Detail, "\n") {
			fmt.Fprintf(w, "  %s\n", l)
		}
	}
	if e.Hint != "" {
		fmt.Fprintf(w, "hint: %s\n", e.Hint)
	}
}
