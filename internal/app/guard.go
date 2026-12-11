package app

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"pgadmin-cli/internal/output"
	"pgadmin-cli/internal/pgadmin"
	"pgadmin-cli/internal/sqlguard"
	"pgadmin-cli/internal/state"
	"pgadmin-cli/internal/tty"
)

const minPassphrase = 8

func needTTY(what string) (*tty.TTY, error) {
	t, err := tty.Open()
	if err != nil {
		return nil, errf("TTY_REQUIRED", "this step must be done by a human in an interactive terminal", "%s needs an interactive terminal", what)
	}
	return t, nil
}

func newPassphrase(ctx context.Context, t *tty.TTY) (string, error) {
	p1, err := t.Password(ctx, "New write passphrase (min 8 chars, not your pgAdmin/DB password): ")
	if err != nil {
		return "", errf("TTY_REQUIRED", "", "%v", err)
	}
	if len([]rune(p1)) < minPassphrase {
		return "", errf("USAGE", "choose a longer passphrase", "passphrase must have at least %d characters", minPassphrase)
	}
	p2, err := t.Password(ctx, "Repeat write passphrase: ")
	if err != nil {
		return "", errf("TTY_REQUIRED", "", "%v", err)
	}
	if p1 != p2 {
		return "", errf("USAGE", "try again", "passphrases do not match")
	}
	return p1, nil
}

func cmdGuard(a *App, ctx context.Context) error {
	sub := "status"
	if len(a.p.args) > 0 {
		sub = a.p.args[0]
	}
	g, err := a.st.LoadGuard()
	if err != nil {
		return errf("STATE", "", "%v", err)
	}
	switch sub {
	case "init", "passwd":
		t, err := needTTY("guard " + sub)
		if err != nil {
			return err
		}
		defer t.Close()
		if sub == "init" && g.Initialized() {
			return errf("USAGE", "use `pgadmin-cli guard passwd` to change it", "write guard is already initialized")
		}
		if sub == "passwd" {
			if !g.Initialized() {
				return errf("GUARD_NOT_INITIALIZED", "run `pgadmin-cli guard init`", "write guard is not initialized")
			}
			if err := a.askPassphrase(ctx, t, "Current write passphrase: ", nil); err != nil {
				return err
			}
		}
		pw, err := newPassphrase(ctx, t)
		if err != nil {
			return err
		}
		if _, err := a.st.UpdateGuard(func(cur *state.Guard) error {
			if sub == "init" && cur.Initialized() {
				return errf("USAGE", "use `pgadmin-cli guard passwd` to change it", "write guard is already initialized")
			}
			return cur.SetPassphrase(pw)
		}); err != nil {
			if ce, ok := err.(*CLIError); ok {
				return ce
			}
			return errf("STATE", "", "%v", err)
		}
		a.audit("guard_"+sub, map[string]any{})
		fmt.Fprintf(a.Stdout, "write guard %s (only an argon2id hash is stored in %s/guard.json)\n", map[string]string{"init": "initialized", "passwd": "passphrase changed"}[sub], a.st.Dir)
		return nil
	case "status":
		status := "not initialized (exec is disabled; a human must run `pgadmin-cli guard init`)"
		if g.Initialized() {
			status = "enabled"
		}
		fmt.Fprintf(a.Stdout, "write guard: %s\n", status)
		if locked, d := g.LockedOut(); locked {
			fmt.Fprintf(a.Stdout, "passphrase:  locked for %s after repeated failures\n", d.Round(time.Second))
		}
		ids, _ := a.st.PlanIDs()
		fmt.Fprintf(a.Stdout, "pending plans: %d\n", len(ids))
		if len(g.LockedDBs) > 0 {
			fmt.Fprintf(a.Stdout, "locked dbs:  %s\n", strings.Join(g.LockedDBs, ", "))
		}
		fmt.Fprintf(a.Stdout, "audit log:   %s\n", a.st.AuditPath())
		return nil
	}
	return usageErr("guard", "unknown guard subcommand %q (init, passwd, status)", sub)
}

// lockTarget validates Server/db against pgAdmin so typos do not create useless locks.
func (a *App) lockTarget(ctx context.Context) (string, error) {
	spec := a.targetSpec()
	if len(a.p.args) == 1 {
		spec = a.p.args[0]
	} else if len(a.p.args) > 1 {
		return "", usageErr(a.cmd, "expected at most one 'Server/db' argument")
	}
	var label string
	err := a.withPgAdmin(ctx, func(c *pgadmin.Client) error {
		t, err := a.resolve(ctx, c, spec)
		if err != nil {
			return err
		}
		label = t.Label
		return nil
	})
	return label, err
}

func cmdLock(a *App, ctx context.Context) error {
	label, err := a.lockTarget(ctx)
	if err != nil {
		return err
	}
	if _, err := a.st.UpdateGuard(func(g *state.Guard) error { g.SetLocked(label, true); return nil }); err != nil {
		return errf("STATE", "", "%v", err)
	}
	a.audit("lock", map[string]any{"target": label})
	fmt.Fprintf(a.Stdout, "writes to %s are locked\n", label)
	return nil
}

func cmdUnlock(a *App, ctx context.Context) error {
	t, err := needTTY("unlock")
	if err != nil {
		return err
	}
	defer t.Close()
	label, err := a.lockTarget(ctx)
	if err != nil {
		return err
	}
	if err := a.askPassphrase(ctx, t, "Write passphrase: ", nil); err != nil {
		return err
	}
	if _, err := a.st.UpdateGuard(func(g *state.Guard) error { g.SetLocked(label, false); return nil }); err != nil {
		return errf("STATE", "", "%v", err)
	}
	a.audit("unlock", map[string]any{"target": label})
	fmt.Fprintf(a.Stdout, "writes to %s are unlocked\n", label)
	return nil
}

func cmdPlans(a *App, ctx context.Context) error {
	sub := "ls"
	if len(a.p.args) > 0 {
		sub = a.p.args[0]
	}
	switch sub {
	case "ls", "list":
		ids, err := a.st.PlanIDs()
		if err != nil {
			return errf("STATE", "", "%v", err)
		}
		var plans []*Plan
		for _, id := range ids {
			p, err := a.loadPlan(id)
			if err != nil {
				continue
			}
			if time.Now().After(p.ExpiresAt) {
				_ = a.st.Remove(a.st.PlanFile(id))
				continue
			}
			plans = append(plans, p)
		}
		sort.Slice(plans, func(i, j int) bool { return plans[i].CreatedAt.Before(plans[j].CreatedAt) })
		cols := []output.Column{{Name: "id"}, {Name: "created"}, {Name: "expires_in"}, {Name: "target"}, {Name: "kind"}, {Name: "rows", Type: "integer"}, {Name: "risk"}, {Name: "sql"}}
		rows := make([][]any, 0, len(plans))
		for _, p := range plans {
			sql := strings.Join(strings.Fields(p.SQL), " ")
			if r := []rune(sql); len(r) > 80 && a.format() == "table" {
				sql = string(r[:79]) + "…"
			}
			rows = append(rows, []any{p.ID, p.CreatedAt.Local().Format(time.DateTime), time.Until(p.ExpiresAt).Round(time.Second).String(),
				p.Target, p.Kind, fmt.Sprint(p.Rows), p.Risk, sql})
		}
		return output.Rows(a.Stdout, a.format(), cols, rows)
	case "show":
		if len(a.p.args) != 2 {
			return usageErr("plans", "usage: pgadmin-cli plans show <id>")
		}
		p, err := a.loadPlan(a.p.args[1])
		if err != nil {
			return err
		}
		// The plan file is user-writable, so only the statement (re-analysed here)
		// is authoritative; the stored preview is shown as recorded, clearly marked.
		an, err := sqlguard.Analyze(p.SQL)
		if err != nil || an.Code != "" {
			return errf("PLAN_INVALID", "remove it with `pgadmin-cli plans rm "+p.ID+"`", "plan %s does not pass the SQL guard", p.ID)
		}
		kind := an.Kind
		if len(an.Targets) > 0 {
			kind += " on " + strings.Join(an.Targets, ", ")
		}
		fmt.Fprintf(a.Stdout, "plan:      %s\ntarget:    %s\nstatement: %s\nkind:      %s (%s)\n",
			p.ID, p.Target, strings.ReplaceAll(strings.TrimSpace(an.SQL), "\n", "\n           "), kind, an.Class)
		fmt.Fprintf(a.Stdout, "\n--- preview as recorded when the plan was created (unverified; `pgadmin-cli approve %s` re-runs it against current data) ---\n", p.ID)
		fmt.Fprint(a.Stdout, p.Preview)
		return nil
	case "rm":
		if len(a.p.args) != 2 {
			return usageErr("plans", "usage: pgadmin-cli plans rm <id>")
		}
		if _, err := a.loadPlan(a.p.args[1]); err != nil {
			return err
		}
		_ = a.st.Remove(a.st.PlanFile(a.p.args[1]))
		a.audit("plan_removed", map[string]any{"plan": a.p.args[1]})
		fmt.Fprintf(a.Stdout, "plan %s removed\n", a.p.args[1])
		return nil
	}
	return usageErr("plans", "unknown plans subcommand %q (ls, show, rm)", sub)
}
