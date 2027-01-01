package main

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/deepnoodle-ai/wonton/cli"
	"github.com/deepnoodle-ai/wonton/tui"
	"golang.org/x/term"
)

// stdoutIsTerminal reports whether ctx.Stdout() is an interactive terminal.
// Falls back to checking the process os.Stdout when the writer is not a file.
func stdoutIsTerminal(ctx *cli.Context) bool {
	if f, ok := ctx.Stdout().(*os.File); ok {
		return term.IsTerminal(int(f.Fd()))
	}
	// Test harnesses use a bytes.Buffer; treat as non-TTY so output stays
	// machine-parseable.
	return false
}

// renderPretty renders a JSON response body as a TTY-friendly view: a table
// for list responses, a key/value stack for single resources. Falls back to
// pretty-printed JSON when the body isn't JSON or has a shape we can't
// confidently render. Writes to ctx.Stdout().
//
// fields is optional — when non-nil it overrides the auto-picked column
// set (lists) or scalar filter (single resources). Used to honor a
// user-supplied --fields projection in pretty mode.
func renderPretty(ctx *cli.Context, body []byte, fields ...string) error {
	if len(body) == 0 {
		return nil
	}
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		_, _ = fmt.Fprintln(ctx.Stdout(), string(body))
		return nil
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return printJSONFallback(ctx, body)
	}
	if items, more, cursor, isList := listShape(obj); isList {
		return renderListTable(ctx, items, more, cursor, fields)
	}
	return renderResourceView(ctx, obj, fields)
}

// listShape detects the conventional pagination envelope:
// {"items": [...], "has_more": bool, "next_cursor": "..."?}.
func listShape(obj map[string]any) (items []any, hasMore bool, nextCursor string, ok bool) {
	raw, present := obj["items"]
	if !present {
		return nil, false, "", false
	}
	arr, isArr := raw.([]any)
	if !isArr {
		return nil, false, "", false
	}
	hm, _ := obj["has_more"].(bool)
	nc, _ := obj["next_cursor"].(string)
	return arr, hm, nc, true
}

// preferredColumnOrder is consulted before alphabetical ordering when picking
// which fields to surface in a list table. Keeps human-relevant identifiers
// to the left.
var preferredColumnOrder = []string{
	"id", "handle", "name", "project_name", "status", "state", "kind", "type",
	"version", "latest_version", "queue", "queues",
	"created_at", "updated_at",
}

// hiddenColumns are fields that tell a reader nothing in a list: a cache key,
// and the caller's own org on every row. --fields still shows them.
var hiddenColumns = map[string]bool{"access_version": true, "org_id": true}

// isWholeField reports whether a field is useless when cut short: an ID or a
// link, which the reader copies.
func isWholeField(name string) bool {
	return name == "id" || name == "url" || strings.HasSuffix(name, "_id") || strings.HasSuffix(name, "_url")
}

// isNameField reports whether a field is how a reader recognizes the item. A
// list keeps it, though a long one may be cut.
func isNameField(name string) bool {
	return name == "name" || name == "handle" || name == "title"
}

// renderListTable picks a stable set of scalar columns from the first row
// and renders the page as a tui table. When explicitFields is non-nil, those
// fields become the columns instead — that's the --fields projection.
func renderListTable(ctx *cli.Context, items []any, hasMore bool, nextCursor string, explicitFields []string) error {
	if len(items) == 0 {
		_, _ = fmt.Fprintln(ctx.Stdout(), "(no results)")
		return nil
	}
	cols := explicitFields
	if len(cols) == 0 {
		cols = pickColumns(items)
	}
	header := make([]tableColumn, len(cols))
	for i, c := range cols {
		header[i] = tableColumn{
			Title: c,
			Whole: isWholeField(c),
			// Fields the user asked for are never left out.
			Optional: len(explicitFields) == 0 && c != "id" && !isNameField(c),
		}
	}
	rows := make([][]string, 0, len(items))
	for _, it := range items {
		row := make([]string, len(cols))
		obj, _ := it.(map[string]any)
		for i, c := range cols {
			row[i] = formatField(c, obj[c])
		}
		rows = append(rows, row)
	}
	if err := printTable(ctx, header, rows); err != nil {
		return err
	}
	footer := fmt.Sprintf("%d shown", len(items))
	if hasMore {
		footer += " — more available"
		if nextCursor != "" {
			footer += " (--cursor " + nextCursor + ")"
		}
	}
	return printView(ctx, tui.Text("%s", footer).Dim(), utf8.RuneCountInString(footer))
}

// tableColumn is one column of printTable.
type tableColumn struct {
	Title string
	// Whole columns are never cut short, even if the table is then wider than
	// the terminal.
	Whole bool
	// Optional columns are left out, the last one first, when the table does
	// not fit the terminal.
	Optional bool
}

// Each table column has two cells of padding, and two more separate it from
// the next one.
const (
	tablePadding = 2
	tableGap     = 2
)

// printTable prints rows as a table that fits the terminal if it can: it
// leaves out Optional columns first, then cuts the ones that are not Whole.
func printTable(ctx *cli.Context, cols []tableColumn, rows [][]string) error {
	widths := make([]int, len(cols))
	total := -tableGap
	keep := make([]int, len(cols))
	for i, col := range cols {
		keep[i] = i
		widths[i] = utf8.RuneCountInString(col.Title)
		for _, row := range rows {
			widths[i] = max(widths[i], utf8.RuneCountInString(row[i]))
		}
		widths[i] += tablePadding
		total += widths[i] + tableGap
	}
	limit := outputWidth(ctx)
	for k := len(keep) - 1; k >= 0 && len(keep) > 1 && total > limit; k-- {
		if i := keep[k]; cols[i].Optional {
			total -= widths[i] + tableGap
			keep = slices.Delete(keep, k, k+1)
		}
	}

	header := make([]tui.TableColumn, len(keep))
	least := -tableGap
	for k, i := range keep {
		header[k] = tui.TableColumn{Title: cols[i].Title}
		if cols[i].Whole {
			header[k].MinWidth = widths[i]
			least += widths[i] + tableGap
		} else {
			least += utf8.RuneCountInString(cols[i].Title) + tableGap
		}
	}
	kept := make([][]string, len(rows))
	for r, row := range rows {
		kept[r] = make([]string, len(keep))
		for k, i := range keep {
			kept[r][k] = row[i]
		}
	}
	selected := -1 // non-interactive: no row highlighted
	return printView(ctx, tui.Table(header, &selected).Rows(kept), least)
}

// outputWidth is the terminal's width, or 80 when stdout is not a terminal.
func outputWidth(ctx *cli.Context) int {
	if f, ok := ctx.Stdout().(*os.File); ok {
		if w, _, err := term.GetSize(int(f.Fd())); err == nil && w > 0 {
			return w
		}
	}
	return 80
}

// printView prints a view as wide as the terminal, or wider when it needs at
// least minWidth cells to show a value whole.
func printView(ctx *cli.Context, view tui.View, minWidth int) error {
	err := tui.Print(view, tui.WithOutput(ctx.Stdout()), tui.WithWidth(max(outputWidth(ctx), minWidth)))
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintln(ctx.Stdout())
	return nil
}

// pickColumns chooses up to 6 columns from the rows' scalar fields, honoring
// preferredColumnOrder. It reads every row, because an optional field may be
// absent from the first one. Non-scalar fields (objects/arrays) are excluded —
// they render badly in a fixed-width table.
func pickColumns(items []any) []string {
	scalars, hidden := map[string]bool{}, map[string]bool{}
	for _, item := range items {
		obj, _ := item.(map[string]any)
		for k, v := range obj {
			if !isScalar(v) {
				continue
			}
			if hiddenColumns[k] {
				hidden[k] = true
			} else {
				scalars[k] = true
			}
		}
	}
	if len(scalars) == 0 {
		scalars = hidden
	}
	picked := []string{}
	seen := map[string]bool{}
	for _, name := range preferredColumnOrder {
		if scalars[name] {
			picked = append(picked, name)
			seen[name] = true
		}
		if len(picked) >= 6 {
			return picked
		}
	}
	remaining := make([]string, 0, len(scalars))
	for k := range scalars {
		if !seen[k] {
			remaining = append(remaining, k)
		}
	}
	sort.Strings(remaining)
	for _, k := range remaining {
		if len(picked) >= 6 {
			break
		}
		picked = append(picked, k)
	}
	if len(picked) == 0 {
		picked = append(picked, "value")
	}
	return picked
}

// renderResourceView renders a single resource as a key/value stack.
// Scalar fields render directly; nested objects/arrays show a count hint so
// the user knows there's more available via --output json. When
// explicitFields is non-nil, only those fields render — preserving the
// caller's order from --fields.
func renderResourceView(ctx *cli.Context, obj map[string]any, explicitFields []string) error {
	keys := explicitFields
	if len(keys) == 0 {
		keys = orderedKeys(obj)
	}
	rows := make([]tui.View, 0, len(keys))
	width := 0
	for _, k := range keys {
		value := formatField(k, obj[k])
		rows = append(rows, tui.KeyValue(k, value))
		if isWholeField(k) {
			width = max(width, utf8.RuneCountInString(k+": "+value))
		}
	}
	if len(rows) == 0 {
		_, _ = fmt.Fprintln(ctx.Stdout(), "(empty)")
		return nil
	}
	return printView(ctx, tui.Stack(rows...), width)
}

// orderedKeys returns object keys in preferredColumnOrder first, then the
// rest alphabetically. Stable across calls so tests can assert on output.
func orderedKeys(obj map[string]any) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, name := range preferredColumnOrder {
		if _, ok := obj[name]; ok {
			out = append(out, name)
			seen[name] = true
		}
	}
	rest := make([]string, 0, len(obj))
	for k := range obj {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	return append(out, rest...)
}

func isScalar(v any) bool {
	switch v.(type) {
	case nil, string, bool, float64, int, int64, json.Number:
		return true
	}
	return false
}

// formatField is formatCell for a named field: an ID or a link stays whole,
// and a timestamp loses its fraction of a second.
func formatField(name string, v any) string {
	s, ok := v.(string)
	if !ok {
		return formatCell(v)
	}
	if isWholeField(name) {
		return s
	}
	if strings.HasSuffix(name, "_at") {
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return t.UTC().Format(time.RFC3339)
		}
	}
	return formatCell(s)
}

// formatCell turns a JSON value into a single-line string suitable for a
// table cell or KeyValue value. Nested objects/arrays collapse to a hint.
func formatCell(v any) string {
	switch x := v.(type) {
	case nil:
		return "—"
	case string:
		return truncate(x, 60)
	case bool:
		if x {
			return "true"
		}
		return "false"
	case float64:
		// Whole numbers render without a trailing ".0".
		if x == float64(int64(x)) {
			return fmt.Sprintf("%d", int64(x))
		}
		return fmt.Sprintf("%g", x)
	case json.Number:
		return string(x)
	case []any:
		return fmt.Sprintf("[%d]", len(x))
	case map[string]any:
		return fmt.Sprintf("{%d fields}", len(x))
	default:
		return fmt.Sprintf("%v", x)
	}
}

func truncate(s string, max int) string {
	runes := []rune(s)
	if max <= 1 || len(runes) <= max {
		return s
	}
	return string(runes[:max-1]) + "…"
}

// printJSONFallback pretty-prints the body as JSON when the pretty renderer
// can't find a structured shape it understands.
func printJSONFallback(ctx *cli.Context, body []byte) error {
	var tmp any
	if err := json.Unmarshal(body, &tmp); err != nil {
		_, _ = fmt.Fprintln(ctx.Stdout(), strings.TrimRight(string(body), "\n"))
		return nil
	}
	pretty, err := json.MarshalIndent(tmp, "", "  ")
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintln(ctx.Stdout(), string(pretty))
	return nil
}
