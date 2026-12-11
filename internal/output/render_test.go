package output

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestJSONRowsTypes(t *testing.T) {
	cols := []Column{{"id", "bigint"}, {"amt", "numeric"}, {"doc", "jsonb"}, {"note", "text"}, {"id", "integer"}}
	rows := [][]any{{"9007199254740993", "12.50", `{"a": [1, 2]}`, "12", nil}}
	var buf bytes.Buffer
	if err := JSONRows(&buf, cols, rows); err != nil {
		t.Fatal(err)
	}
	want := "[\n" + `{"id":9007199254740993,"amt":12.50,"doc":{"a":[1,2]},"note":"12","id_2":null}` + "\n]\n"
	if !json.Valid(buf.Bytes()) {
		t.Fatalf("invalid JSON: %s", buf.String())
	}
	if buf.String() != want {
		t.Fatalf("got  %s\nwant %s", buf.String(), want)
	}
}

func TestTableAlignsWideCharsAndEscapes(t *testing.T) {
	var buf bytes.Buffer
	cols := []Column{{"name", "text"}, {"n", "integer"}}
	if err := TableRows(&buf, cols, [][]any{{"客户", json.Number("1")}, {"a\nb", nil}}); err != nil {
		t.Fatal(err)
	}
	want := "name  n\n客户  1\na\\nb  NULL\n"
	if buf.String() != want {
		t.Fatalf("got\n%q\nwant\n%q", buf.String(), want)
	}
}

func TestCSVNullAndQuoting(t *testing.T) {
	var buf bytes.Buffer
	if err := CSV(&buf, []Column{{"a", "text"}, {"b", "text"}}, [][]any{{`x,"y"`, nil}}); err != nil {
		t.Fatal(err)
	}
	if want := "a,b\n\"x,\"\"y\"\"\",\n"; buf.String() != want {
		t.Fatalf("got %q want %q", buf.String(), want)
	}
}
