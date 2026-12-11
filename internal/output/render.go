// Package output renders result sets as compact tables, JSON or CSV.
package output

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

type Column struct {
	Name string
	Type string
}

const (
	FormatTable = "table"
	FormatJSON  = "json"
	FormatCSV   = "csv"
)

func ValidFormat(f string) bool { return f == FormatTable || f == FormatJSON || f == FormatCSV }

// Text renders a value for table/CSV output. ok=false means SQL NULL.
func Text(v any) (string, bool) {
	switch x := v.(type) {
	case nil:
		return "", false
	case string:
		return x, true
	case json.Number:
		return x.String(), true
	case bool:
		return strconv.FormatBool(x), true
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64), true
	default:
		b, _ := json.Marshal(x)
		return string(b), true
	}
}

var numRe = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][-+]?[0-9]+)?$`)

var numericTypes = map[string]bool{
	"smallint": true, "integer": true, "bigint": true, "oid": true, "real": true,
	"double precision": true, "numeric": true, "int2": true, "int4": true, "int8": true,
	"float4": true, "float8": true, "money": false,
}

// jsonValue renders a cell as a JSON token, keeping numbers/json columns typed.
func jsonValue(v any, typ string) []byte {
	switch x := v.(type) {
	case nil:
		return []byte("null")
	case json.Number:
		return []byte(x.String())
	case bool:
		return []byte(strconv.FormatBool(x))
	case string:
		t := strings.TrimSuffix(typ, "[]")
		if numericTypes[typ] && numRe.MatchString(x) {
			return []byte(x)
		}
		if (t == "json" || t == "jsonb") && typ == t && json.Valid([]byte(x)) {
			var buf bytes.Buffer
			if json.Compact(&buf, []byte(x)) == nil {
				return buf.Bytes()
			}
		}
		b, _ := json.Marshal(x)
		return b
	default:
		b, _ := json.Marshal(x)
		return b
	}
}

// UniqueNames makes duplicate column names distinct (a, a_2, a_3) for JSON keys.
func UniqueNames(cols []Column) []string {
	seen := map[string]int{}
	out := make([]string, len(cols))
	for i, c := range cols {
		seen[c.Name]++
		if seen[c.Name] > 1 {
			out[i] = fmt.Sprintf("%s_%d", c.Name, seen[c.Name])
		} else {
			out[i] = c.Name
		}
	}
	return out
}

// JSONRows writes rows as a JSON array of objects with column order preserved.
func JSONRows(w io.Writer, cols []Column, rows [][]any) error {
	names := UniqueNames(cols)
	var b bytes.Buffer
	b.WriteString("[")
	for i, r := range rows {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString("\n{")
		for j, c := range cols {
			if j > 0 {
				b.WriteString(",")
			}
			k, _ := json.Marshal(names[j])
			b.Write(k)
			b.WriteString(":")
			var v any
			if j < len(r) {
				v = r[j]
			}
			b.Write(jsonValue(v, c.Type))
		}
		b.WriteString("}")
	}
	if len(rows) > 0 {
		b.WriteString("\n")
	}
	b.WriteString("]\n")
	_, err := w.Write(b.Bytes())
	return err
}

// JSONObject renders a single row as an ordered JSON object (used for embedding).
func JSONObject(cols []Column, r []any) json.RawMessage {
	var b bytes.Buffer
	names := UniqueNames(cols)
	b.WriteString("{")
	for j, c := range cols {
		if j > 0 {
			b.WriteString(",")
		}
		k, _ := json.Marshal(names[j])
		b.Write(k)
		b.WriteString(":")
		var v any
		if j < len(r) {
			v = r[j]
		}
		b.Write(jsonValue(v, c.Type))
	}
	b.WriteString("}")
	return b.Bytes()
}

func CSV(w io.Writer, cols []Column, rows [][]any) error {
	cw := csv.NewWriter(w)
	h := make([]string, len(cols))
	for i, c := range cols {
		h[i] = c.Name
	}
	if err := cw.Write(h); err != nil {
		return err
	}
	for _, r := range rows {
		rec := make([]string, len(cols))
		for j := range cols {
			if j < len(r) {
				rec[j], _ = Text(r[j])
			}
		}
		if err := cw.Write(rec); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

// cellText makes a value single-line for tables.
func cellText(v any) string {
	s, ok := Text(v)
	if !ok {
		return "NULL"
	}
	r := strings.NewReplacer("\r\n", `\n`, "\n", `\n`, "\r", `\r`, "\t", `\t`)
	return r.Replace(s)
}

// Width returns the display width, counting East Asian wide characters as 2.
func Width(s string) int {
	w := 0
	for _, r := range s {
		switch {
		case r == 0 || unicode.Is(unicode.Mn, r):
		case isWide(r):
			w += 2
		default:
			w++
		}
	}
	return w
}

func isWide(r rune) bool {
	return (r >= 0x1100 && r <= 0x115F) || (r >= 0x2E80 && r <= 0xA4CF) || (r >= 0xAC00 && r <= 0xD7A3) ||
		(r >= 0xF900 && r <= 0xFAFF) || (r >= 0xFE30 && r <= 0xFE4F) || (r >= 0xFF00 && r <= 0xFF60) ||
		(r >= 0xFFE0 && r <= 0xFFE6) || (r >= 0x1F300 && r <= 0x1F64F) || (r >= 0x1F900 && r <= 0x1F9FF) ||
		(r >= 0x20000 && r <= 0x3FFFD)
}

// Table writes a compact, borderless table: header line then rows, columns separated by two spaces.
func Table(w io.Writer, header []string, rows [][]string) error {
	widths := make([]int, len(header))
	for i, h := range header {
		widths[i] = Width(h)
	}
	for _, r := range rows {
		for i := range header {
			if i < len(r) {
				if cw := Width(r[i]); cw > widths[i] {
					widths[i] = cw
				}
			}
		}
	}
	var b bytes.Buffer
	line := func(cells []string) {
		for i := range header {
			c := ""
			if i < len(cells) {
				c = cells[i]
			}
			b.WriteString(c)
			if i < len(header)-1 {
				b.WriteString(strings.Repeat(" ", widths[i]-Width(c)+2))
			}
		}
		b.WriteString("\n")
	}
	line(header)
	for _, r := range rows {
		line(r)
	}
	_, err := w.Write(b.Bytes())
	return err
}

func TableRows(w io.Writer, cols []Column, rows [][]any) error {
	h := make([]string, len(cols))
	for i, c := range cols {
		h[i] = c.Name
	}
	cells := make([][]string, len(rows))
	for i, r := range rows {
		cells[i] = make([]string, len(cols))
		for j := range cols {
			var v any
			if j < len(r) {
				v = r[j]
			}
			cells[i][j] = cellText(v)
		}
	}
	return Table(w, h, cells)
}

// Rows renders a result set in the requested format.
func Rows(w io.Writer, format string, cols []Column, rows [][]any) error {
	switch format {
	case FormatJSON:
		return JSONRows(w, cols, rows)
	case FormatCSV:
		return CSV(w, cols, rows)
	default:
		return TableRows(w, cols, rows)
	}
}
