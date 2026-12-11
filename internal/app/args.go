package app

import (
	"strconv"
	"strings"
)

type flagKind int

const (
	boolFlag flagKind = iota
	strFlag
)

type flagSpec struct {
	Name  string // long name without dashes
	Short string // optional one-letter alias
	Kind  flagKind
}

type parsed struct {
	flags map[string]string
	set   map[string]bool
	args  []string
}

func (p *parsed) str(name string) string { return p.flags[name] }
func (p *parsed) has(name string) bool   { return p.set[name] }

func (p *parsed) intVal(cmd, name string, def, min, max int) (int, error) {
	if !p.set[name] {
		return def, nil
	}
	n, err := strconv.Atoi(p.flags[name])
	if err != nil || n < min || n > max {
		return 0, usageErr(cmd, "--%s must be an integer between %d and %d", name, min, max)
	}
	return n, nil
}

var globalFlags = []flagSpec{
	{Name: "url", Kind: strFlag},
	{Name: "insecure", Kind: boolFlag},
	{Name: "no-proxy", Kind: boolFlag},
	{Name: "timeout", Kind: strFlag},
	{Name: "help", Short: "h", Kind: boolFlag},
}

// looksLikeFlag tells flags from SQL that merely starts with "-", such as a
// leading "-- comment": flag names never contain whitespace (values may, e.g.
// --db='Prod PG/crm', so only the part before "=" is checked).
func looksLikeFlag(a string) bool {
	name, _, _ := strings.Cut(strings.TrimLeft(a, "-"), "=")
	return name != "" && !strings.ContainsAny(name, " \t\r\n")
}

// parseArgs accepts flags anywhere (interleaved with positionals); `--` ends flag parsing.
// A lone `-` is a positional argument.
func parseArgs(cmd string, args []string, specs []flagSpec) (*parsed, error) {
	all := append(append([]flagSpec{}, globalFlags...), specs...)
	byName := map[string]flagSpec{}
	for _, s := range all {
		byName[s.Name] = s
		if s.Short != "" {
			byName[s.Short] = s
		}
	}
	p := &parsed{flags: map[string]string{}, set: map[string]bool{}}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			p.args = append(p.args, args[i+1:]...)
			break
		}
		if len(a) < 2 || a[0] != '-' || !looksLikeFlag(a) {
			p.args = append(p.args, a)
			continue
		}
		name := strings.TrimLeft(a, "-")
		long := strings.HasPrefix(a, "--")
		var val string
		hasVal := false
		if k := strings.IndexByte(name, '='); k >= 0 {
			name, val, hasVal = name[:k], name[k+1:], true
		}
		spec, ok := byName[name]
		if !ok || (!long && spec.Short != name) || (long && spec.Name != name) {
			return nil, usageErr(cmd, "unknown flag %s", a)
		}
		switch spec.Kind {
		case boolFlag:
			if hasVal {
				b, err := strconv.ParseBool(val)
				if err != nil {
					return nil, usageErr(cmd, "flag --%s expects true/false", spec.Name)
				}
				if !b {
					delete(p.set, spec.Name)
					delete(p.flags, spec.Name)
					continue
				}
			}
			p.flags[spec.Name] = "true"
		case strFlag:
			if !hasVal {
				if i+1 >= len(args) {
					return nil, usageErr(cmd, "flag %s needs a value", a)
				}
				i++
				val = args[i]
			}
			p.flags[spec.Name] = val
		}
		p.set[spec.Name] = true
	}
	return p, nil
}
