package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/deepnoodle-ai/wonton/cli"
)

func TestPickColumnsHonorsPriorityOrder(t *testing.T) {
	items := []any{
		map[string]any{
			"id":         "loop_1",
			"name":       "Loop",
			"handle":     "loop",
			"created_at": "2025-01-01T00:00:00Z",
			"spec":       map[string]any{"steps": []any{}}, // non-scalar — excluded
			"weird_key":  "x",
		},
	}
	cols := pickColumns(items)
	want := []string{"id", "handle", "name", "created_at", "weird_key"}
	if strings.Join(cols, ",") != strings.Join(want, ",") {
		t.Fatalf("got %v, want %v", cols, want)
	}
}

func TestFormatCellShortensStringsAndShowsObjectHints(t *testing.T) {
	cases := []struct {
		in   any
		want string
	}{
		{nil, "—"},
		{"short", "short"},
		{strings.Repeat("a", 80), strings.Repeat("a", 59) + "…"},
		{true, "true"},
		{float64(42), "42"},
		{float64(3.14), "3.14"},
		{[]any{1, 2, 3}, "[3]"},
		{map[string]any{"a": 1, "b": 2}, "{2 fields}"},
	}
	for _, c := range cases {
		got := formatCell(c.in)
		if got != c.want {
			t.Errorf("formatCell(%v) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestListShapeDetection(t *testing.T) {
	listObj := map[string]any{
		"items":       []any{map[string]any{"id": "x"}},
		"has_more":    true,
		"next_cursor": "c1",
	}
	items, more, cursor, ok := listShape(listObj)
	if !ok || len(items) != 1 || !more || cursor != "c1" {
		t.Fatalf("listShape mis-detected: items=%v more=%v cursor=%q ok=%v", items, more, cursor, ok)
	}

	// Single resource (no items) — should not be detected as a list.
	resObj := map[string]any{"id": "x", "name": "y"}
	if _, _, _, ok := listShape(resObj); ok {
		t.Fatalf("single resource mis-detected as list")
	}
}

// TestOrderedKeysPutsPriorityFieldsFirst keeps key/value rendering stable so
// readers can scan resources in a predictable order.
func TestOrderedKeysPutsPriorityFieldsFirst(t *testing.T) {
	obj := map[string]any{
		"zeta":       "z",
		"id":         "i",
		"alpha":      "a",
		"name":       "n",
		"updated_at": "u",
		"handle":     "h",
	}
	got := orderedKeys(obj)
	// Priority order goes: id, handle, name, ..., updated_at, then alphabetical
	// for the rest.
	want := []string{"id", "handle", "name", "updated_at", "alpha", "zeta"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func prettyList(t *testing.T, body string, args ...string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	args = append([]string{"projects", "list", "--output", "pretty", "--api-url", srv.URL, "--api-key", "mbx_test"}, args...)
	result := newApp().Test(t, cli.TestArgs(args...))
	if !result.Success() {
		t.Fatalf("projects list failed: %v\n%s", result.Err, result.Stderr)
	}
	return result.Stdout
}

// At 80 columns a list keeps IDs and names whole. It leaves out what does not
// fit, and never shows a cache key.
func TestPrettyListKeepsIDsAndNames(t *testing.T) {
	const id, cursor = "prj_01manvafn7edkansak4empbm40", "eyJ0IjoiMjAyNi0xMi0zMVQwMDowMDowMFoiLCJpZCI6InByal8wMW1hbnZhZm43ZWQifQ"
	body := `{"items":[{"id":"prj_1","name":"First"},{"id":"` + id + `","name":"Competitive intelligence",` +
		`"access_version":"0123456789abcdef0123456789abcdef","closed":false,` +
		`"created_at":"2026-12-25T05:38:31.123456Z","updated_at":"2026-12-25T05:38:31.123456Z"}],` +
		`"has_more":true,"next_cursor":"` + cursor + `"}`
	out := prettyList(t, body)
	for _, want := range []string{id, "Competitive intelligence", cursor} {
		mustContain(t, out, want)
	}
	for _, not := range []string{"access_version", "…", ".123456"} {
		if strings.Contains(out, not) {
			t.Errorf("output has %q:\n%s", not, out)
		}
	}
	// Fields the user names all appear, and an ID is still whole.
	out = prettyList(t, body, "--fields", "id,name")
	mustContain(t, out, id)
}

func TestPrettyListReadsColumnsFromEveryRow(t *testing.T) {
	cols := pickColumns([]any{
		map[string]any{"id": "table_1", "name": "a"},
		map[string]any{"id": "table_2", "name": "b", "project_name": "Matter", "org_id": "org_1"},
	})
	if got := strings.Join(cols, ","); got != "id,name,project_name" {
		t.Fatalf("columns = %s", got)
	}
}

func TestPickColumnsShowsHiddenFieldsWhenThereIsNothingElse(t *testing.T) {
	cols := pickColumns([]any{map[string]any{"org_id": "org_1", "tags": []any{}}})
	if got := strings.Join(cols, ","); got != "org_id" {
		t.Fatalf("columns = %s", got)
	}
}

func TestFormatFieldKeepsLinksWhole(t *testing.T) {
	link := "https://storage.example.com/" + strings.Repeat("x", 500)
	for _, name := range []string{"url", "download_url"} {
		if got := formatField(name, link); got != link {
			t.Errorf("%s was cut to %q", name, got)
		}
	}
}

// A column wider than the terminal is left out only if another one remains.
func TestPrettyListKeepsItsOnlyColumn(t *testing.T) {
	link := "https://example.com/" + strings.Repeat("x", 200)
	mustContain(t, prettyList(t, `{"items":[{"url":"`+link+`"}],"has_more":false}`), link)
}
