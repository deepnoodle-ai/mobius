package main

import (
	"bytes"
	"fmt"
	"go/format"
	"slices"
	"sort"
	"strings"
)

// Plan is the fully-resolved list of commands the generator will emit,
// together with the import set it needs.
type Plan struct {
	Commands []PlannedCommand
}

// PlannedCommand is one CLI command the generator is going to write.
type PlannedCommand struct {
	OperationID string
	Group       string // subcommand group (e.g. "loops"); empty for root-level
	Command     string // leaf command name (e.g. "list")
	Description string
	NoAuth      bool // the operation takes no credential (`security: []`)

	Method     *Method     // source method on *ClientWithResponses
	PathParams []PathArg   // in signature order
	QueryBlock *QueryBlock // non-nil if method takes *{OpId}Params
	Body       *BodyArg    // non-nil if method takes a JSONRequestBody
}

// PathArg is a path parameter. By default the CLI takes it as a positional
// argument; Fixed and FlagDefault are the two exceptions.
type PathArg struct {
	GoName      string // signature argument name (e.g. "id")
	FlagName    string // kebab-case CLI flag name (e.g. "id")
	GoType      string // e.g. "AgentPathParam" or "string"
	Description string // help text from the OpenAPI parameter description
	IsInt       bool
	IsInt64     bool
	// Fixed is the value the command always sends. The CLI does not show the
	// parameter.
	Fixed string
	// FlagDefault makes the parameter an optional flag that sends this value
	// when the flag is absent or empty.
	FlagDefault string
	// ArgDefault makes the parameter an optional argument that sends this
	// value when the user leaves it out.
	ArgDefault string
}

// positional reports whether the user types the parameter as an argument.
func (p PathArg) positional() bool { return p.Fixed == "" && p.FlagDefault == "" }

// The path parameter that names an organization, and the value that means the
// caller's active one. Commands send it for the user, except in the
// organizations group, where the organization is what the command acts on.
const (
	orgPathParam     = "org_id"
	currentOrgValue  = "current"
	organizationsTag = "organizations"
)

// QueryBlock captures the *{OpId}Params query-params struct.
type QueryBlock struct {
	TypeName string // e.g. "ListChannelsParams"
	Fields   []QueryField
}

// QueryField is one field of a query-params struct, surfaced as a CLI flag.
type QueryField struct {
	GoField     string // struct field name (e.g. "Kind")
	FlagName    string // kebab-case CLI flag name (e.g. "kind")
	Description string // help text from the OpenAPI parameter description
	ElemType    string // unwrapped element type: "string", "int", "bool", or a named alias
	Kind        string // "string", "int", "bool", "strings" (for []string), "skip"
	Required    bool   // true if the struct field is non-pointer
	// DefaultTrue marks a boolean parameter the server applies when it is
	// omitted. Such a flag gets a `--no-<flag>` companion so turning the
	// behavior off reads as a switch rather than as `--flag=false`.
	DefaultTrue bool
}

// BodyArg captures a typed JSON request body.
type BodyArg struct {
	GoName   string      // signature argument name (e.g. "body")
	TypeName string      // e.g. "CreateChannelJSONRequestBody"
	Fields   []BodyField // per-field flags extracted from the underlying request struct
	Required bool        // mirrors requestBody.required; false ⇒ a bodyless call is valid
	// AllowEmpty skips the "at least one flag or --file" guard for a body
	// whose fields are all optional but whose empty form is a real request.
	AllowEmpty bool
}

// BodyField is one field of a JSON request body, surfaced as a CLI flag.
// Required=true means the Go type is non-pointer (and so the server requires
// the field). When --file supplies the value, flags act as overrides.
type BodyField struct {
	GoField     string // struct field name (e.g. "Name")
	FlagName    string // kebab-case CLI flag name (e.g. "name")
	JSONName    string // wire name (e.g. "display_name"); keys --file presence checks
	Description string // help text
	ElemType    string // unwrapped element type (e.g. "string", or a named alias)
	Kind        string // "string", "int", "int64", "bool", "strings", "skip"
	Required    bool   // true if the struct field is non-pointer
	// EmptyOK marks a required string whose empty value is real, so the
	// required check tests key presence instead of the zero value.
	EmptyOK bool
	// ServerChecked marks a required field whose rule depends on other
	// fields. The command does not check it; the server does.
	ServerChecked bool
}

// buildPlan resolves every ClientWithResponses method against the OpenAPI spec
// and the override table, producing a deterministic list of commands.
func buildPlan(client *ClientInfo, spec map[string]*SpecOp, overrides map[string]Override) (*Plan, []string) {
	var (
		plan  Plan
		warns []string
	)
	// Operations the first pass already reported on, so the reverse pass
	// below doesn't warn about them a second time under the wrong reason.
	warned := map[string]bool{}

	// Sort method names for stable output.
	names := make([]string, 0, len(client.Methods))
	for n := range client.Methods {
		names = append(names, n)
	}
	sort.Strings(names)

	for _, name := range names {
		method := client.Methods[name]
		opID := lowerFirst(name)
		op := spec[opID]
		if op == nil {
			warns = append(warns, fmt.Sprintf("skip %s: no matching operationId in spec", name))
			continue
		}
		ov := overrides[opID]
		if ov.Skip {
			continue
		}

		pc := PlannedCommand{
			OperationID: opID,
			Method:      method,
			Group:       firstNonEmpty(ov.Group, groupFromSpec(op)),
			Command:     firstNonEmpty(ov.Command, commandLeaf(opID)),
			Description: firstNonEmpty(ov.Description, op.Summary),
			NoAuth:      op.NoAuth,
		}
		if pc.Group == "" {
			warns = append(warns, fmt.Sprintf("skip %s: no tag or derivable group", name))
			warned[opID] = true
			continue
		}
		if pc.Description == "" {
			pc.Description = fmt.Sprintf("%s %s", strings.ToUpper(op.Method), op.Path)
		}

		ok, reason := classifyParams(method, client, &pc)
		if !ok {
			warns = append(warns, fmt.Sprintf("skip %s: %s", name, reason))
			warned[opID] = true
			continue
		}
		if pc.Body != nil {
			pc.Body.Required = op.BodyRequired
			pc.Body.AllowEmpty = ov.AllowEmptyBody
			for _, name := range ov.EmptyStringFields {
				found := false
				for i := range pc.Body.Fields {
					if pc.Body.Fields[i].JSONName == name {
						pc.Body.Fields[i].EmptyOK = true
						found = true
					}
				}
				if !found {
					warns = append(warns, fmt.Sprintf("override %s: no body field %q", opID, name))
				}
			}
			for _, name := range ov.ServerCheckedFields {
				found := false
				for i := range pc.Body.Fields {
					if pc.Body.Fields[i].JSONName == name {
						pc.Body.Fields[i].ServerChecked = true
						found = true
					}
				}
				if !found {
					warns = append(warns, fmt.Sprintf("override %s: no body field %q", opID, name))
				}
			}
		}
		if pc.QueryBlock != nil && op != nil {
			for i := range pc.QueryBlock.Fields {
				f := &pc.QueryBlock.Fields[i]
				jsonName := strings.ReplaceAll(f.FlagName, "-", "_")
				if desc, ok := op.ParamDescriptions[jsonName]; ok {
					f.Description = desc
				}
				if f.Kind == "bool" && !f.Required && op.ParamDefaultTrue[jsonName] {
					f.DefaultTrue = true
				}
			}
		}
		if op != nil {
			for i := range pc.PathParams {
				p := &pc.PathParams[i]
				paramName := strings.ReplaceAll(p.FlagName, "-", "_")
				if desc, ok := op.ParamDescriptions[paramName]; ok {
					p.Description = desc
				}
				if paramName == orgPathParam && pc.Group != organizationsTag {
					p.Fixed = currentOrgValue
				}
				p.FlagDefault = ov.PathFlags[paramName]
				p.ArgDefault = ov.ArgDefaults[paramName]
			}
			for _, names := range []map[string]string{ov.PathFlags, ov.ArgDefaults} {
				for name := range names {
					if !slices.ContainsFunc(pc.PathParams, func(p PathArg) bool {
						return strings.ReplaceAll(p.FlagName, "-", "_") == name
					}) {
						warns = append(warns, fmt.Sprintf("override %s: no path parameter %q", opID, name))
					}
				}
			}
		}
		plan.Commands = append(plan.Commands, pc)
	}

	// Reverse pass: an operation the client only exposes in its raw-body form
	// (multipart uploads) never reaches the loop above, so without this it
	// would disappear from the CLI silently. Every intentional omission
	// carries a Skip override; anything else is a gap to close.
	planned := make(map[string]bool, len(plan.Commands))
	for _, c := range plan.Commands {
		planned[c.OperationID] = true
	}
	missing := make([]string, 0, len(spec))
	for opID := range spec {
		if planned[opID] || warned[opID] || overrides[opID].Skip {
			continue
		}
		missing = append(missing, opID)
	}
	sort.Strings(missing)
	for _, opID := range missing {
		warns = append(warns, fmt.Sprintf(
			"skip %s: no typed client method (raw-body only?) — hand-write the command and add a Skip override", opID))
	}

	return &plan, warns
}

// classifyParams walks the method signature and fills in path/query/body on
// the PlannedCommand. Returns (false, reason) if the signature is too exotic
// for the generator to handle.
func classifyParams(m *Method, client *ClientInfo, pc *PlannedCommand) (bool, string) {
	for _, p := range m.Params {
		switch {
		case strings.HasPrefix(p.Type, "*") && strings.HasSuffix(p.Type, "Params"):
			// Query params struct.
			tname := strings.TrimPrefix(p.Type, "*")
			si := client.ParamStructs[tname]
			if si == nil {
				return false, fmt.Sprintf("unknown params struct %q", tname)
			}
			qb := &QueryBlock{TypeName: tname}
			for _, f := range si.Fields {
				qf := resolveQueryField(f, client)
				if qf.Kind == "skip" {
					continue
				}
				qb.Fields = append(qb.Fields, qf)
			}
			pc.QueryBlock = qb
		case strings.HasSuffix(p.Type, "JSONRequestBody"):
			ba := &BodyArg{GoName: p.Name, TypeName: p.Type}
			if si := client.BodyStructs[p.Type]; si != nil {
				for _, f := range si.Fields {
					ba.Fields = append(ba.Fields, resolveBodyField(f, client))
				}
			}
			pc.Body = ba
		case isSimplePathParam(p.Type, client):
			kind := underlyingKind(p.Type, client)
			arg := PathArg{
				GoName:   p.Name,
				FlagName: toKebab(p.Name),
				GoType:   p.Type,
				IsInt:    kind == "int",
				IsInt64:  kind == "int64",
			}
			pc.PathParams = append(pc.PathParams, arg)
		default:
			return false, fmt.Sprintf("unsupported parameter type %q", p.Type)
		}
	}
	return true, ""
}

// resolveBodyField maps a request-body struct field to a CLI flag descriptor.
// Unlike query params, body fields may be non-pointer (required). Composite
// types — named structs, slices, maps — are surfaced as cli.String flags that
// accept a JSON literal and are unmarshaled at runtime.
func resolveBodyField(f FieldInfo, client *ClientInfo) BodyField {
	bf := BodyField{
		GoField:     f.GoName,
		FlagName:    toKebab(firstNonEmpty(f.JSONTag, f.GoName)),
		JSONName:    firstNonEmpty(f.JSONTag, f.GoName),
		Description: f.Doc,
	}
	elem := f.Type
	if strings.HasPrefix(elem, "*") {
		elem = strings.TrimPrefix(elem, "*")
	} else if !f.Omit {
		// Non-pointer + no omitempty means the field is required on the wire.
		// A non-pointer tagged omitempty is still optional (oapi-codegen emits
		// this for a handful of map/interface fields).
		bf.Required = true
	}
	// Slices: []string (optionally via alias) maps to cli.Strings; anything
	// else becomes a JSON-string flag.
	if strings.HasPrefix(elem, "[]") {
		inner := strings.TrimPrefix(elem, "[]")
		if underlyingKind(inner, client) == "string" {
			bf.ElemType = elem
			bf.Kind = "strings"
			return bf
		}
		bf.Kind = "json"
		return bf
	}
	bf.ElemType = elem
	switch underlyingKind(elem, client) {
	case "string":
		bf.Kind = "string"
	case "int":
		bf.Kind = "int"
	case "int64":
		bf.Kind = "int64"
	case "bool":
		bf.Kind = "bool"
	default:
		bf.Kind = "json"
	}
	return bf
}

// resolveQueryField maps a struct field to a CLI flag descriptor. Oapi-codegen
// represents required query parameters as values and optional parameters as
// pointers, so both shapes must be surfaced by the CLI.
func resolveQueryField(f FieldInfo, client *ClientInfo) QueryField {
	qf := QueryField{
		GoField:     f.GoName,
		FlagName:    toKebab(firstNonEmpty(f.JSONTag, f.GoName)),
		Description: f.Doc,
	}
	elem := f.Type
	if strings.HasPrefix(elem, "*") {
		elem = strings.TrimPrefix(elem, "*")
	} else {
		qf.Required = true
	}
	// []string → cli.Strings
	if strings.HasPrefix(elem, "[]") {
		inner := strings.TrimPrefix(elem, "[]")
		if underlyingKind(inner, client) == "string" {
			qf.ElemType = elem
			qf.Kind = "strings"
			return qf
		}
		qf.Kind = "skip"
		return qf
	}
	qf.ElemType = elem
	// time.Time query params (date-time schemas) surface as string flags and
	// are parsed as RFC3339 when the request is built.
	if elem == "time.Time" {
		qf.Kind = "time"
		return qf
	}
	switch underlyingKind(elem, client) {
	case "string":
		qf.Kind = "string"
	case "int":
		qf.Kind = "int"
	case "int64":
		qf.Kind = "int64"
	case "bool":
		qf.Kind = "bool"
	default:
		qf.Kind = "skip"
	}
	return qf
}

// negatedFlagName is the companion switch for a boolean flag the server
// applies by default: --recursive → --no-recursive.
func negatedFlagName(flag string) string { return "no-" + flag }

// underlyingKind returns "string", "int", "bool", or "" for a named type,
// following type-alias chains recorded in client.TypeAliases.
func underlyingKind(t string, client *ClientInfo) string {
	seen := map[string]bool{}
	for !seen[t] {
		seen[t] = true
		switch t {
		case "string", "int", "int64", "bool":
			return t
		}
		next, ok := client.TypeAliases[t]
		if !ok {
			return ""
		}
		t = next
	}
	return ""
}

func isBuiltin(t string) bool {
	switch t {
	case "string", "int", "int64", "bool":
		return true
	}
	return false
}

// summarizeHelp turns an OpenAPI description into a one-line CLI help
// string. It takes the first paragraph (up to a blank line, the schema-doc
// convention for "short summary") and collapses whitespace.
//
// It does not cut the paragraph. Flag descriptions carry constraints such as
// enum values and deprecation notes, and any cut point drops some of them.
// wonton's help renderer prints the string verbatim and the terminal
// soft-wraps it, so a long paragraph stays readable. Put detail that does not
// belong in help after a blank line in the spec.
func summarizeHelp(s string) string {
	s = strings.TrimSpace(s)
	if idx := strings.Index(s, "\n\n"); idx > 0 {
		s = s[:idx]
	}
	return strings.Join(strings.Fields(s), " ")
}

// presenceChecked reports whether a required field's zero value (false, [],
// 0, or an allowed "") is a valid answer, so its required check tests
// whether the flag or --file set it instead of testing the value.
func presenceChecked(f BodyField) bool {
	switch f.Kind {
	case "bool", "strings", "int", "int64":
		return true
	}
	return f.EmptyOK
}

// needsFileKeys reports whether a body has a presence-checked required
// field that is settable by flag, so the command decodes --file with
// readJSONBodyKeys.
func needsFileKeys(body *BodyArg) bool {
	for _, f := range body.Fields {
		if presenceChecked(f) && f.Required && !f.ServerChecked && !isReservedFlag(f.FlagName) {
			return true
		}
	}
	return false
}

// isReservedFlag reports whether a body-field flag name would collide with a
// global flag or the body file flag. Such fields stay file-only.
func isReservedFlag(name string) bool {
	switch name {
	case "api-url", "api-key", "profile", "log-level",
		"output", "fields", "quiet", "var", "file", "dry-run":
		return true
	}
	return false
}

// isTagMapField reports whether a body field is the conventional Azure-style
// tag map. Such fields get a friendlier --tag KEY=VALUE repeatable surface
// instead of the default --tags <JSON> flag.
func isTagMapField(f BodyField) bool {
	if f.FlagName != "tags" {
		return false
	}
	t := strings.TrimPrefix(f.ElemType, "[]")
	t = strings.TrimPrefix(t, "*")
	return t == "TagMap"
}

func commandTailField(c PlannedCommand) *BodyField {
	if c.OperationID != "startEnvironmentWorker" || c.Body == nil {
		return nil
	}
	for i := range c.Body.Fields {
		f := &c.Body.Fields[i]
		if f.FlagName == "command" && f.Kind == "strings" {
			return f
		}
	}
	return nil
}

func isCommandTailField(c PlannedCommand, f BodyField) bool {
	tail := commandTailField(c)
	return tail != nil && tail.GoField == f.GoField && tail.FlagName == f.FlagName
}

func isSimplePathParam(t string, client *ClientInfo) bool {
	switch underlyingKind(t, client) {
	case "string", "int", "int64":
		return true
	}
	return false
}

// groupFromSpec derives a subcommand group from an operation's first tag, or
// from the first path segment as a fallback.
func groupFromSpec(op *SpecOp) string {
	if op.Tag != "" {
		return toKebab(op.Tag)
	}
	parts := strings.Split(strings.Trim(op.Path, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		return ""
	}
	return toKebab(parts[0])
}

// commandLeaf turns an operationId into a short command name by stripping the
// verb-like prefix (list/get/create/update/delete) and everything after it.
// Example: "listLoops" -> "list", "getChannelMessage" -> "get-message"
// (we keep any noun suffix past the resource name so sibling operations on
// the same resource don't collide).
func commandLeaf(opID string) string {
	verbs := []string{
		"list", "get", "create", "update", "delete", "revoke", "rotate",
		"cancel", "retry", "bulk", "add", "remove", "send", "claim",
		"disconnect", "handle", "heartbeat",
	}
	lo := opID
	for _, v := range verbs {
		if strings.HasPrefix(lo, v) && len(lo) > len(v) {
			rest := lo[len(v):]
			// Strip the immediate resource token (first PascalCase word).
			trimmed := stripLeadingWord(rest)
			if trimmed == "" {
				return v
			}
			return v + "-" + toKebab(lowerFirst(trimmed))
		}
	}
	return toKebab(opID)
}

// stripLeadingWord removes the first PascalCase word from s. It assumes s
// begins with an uppercase letter (because it comes after a lowercase verb).
//
// Initialism runs (e.g. "API", "URL") are treated as a single word, so
// stripLeadingWord("APIKey") returns "Key" rather than "PIKey".
func stripLeadingWord(s string) string {
	if s == "" {
		return ""
	}
	// Initialism run: two or more consecutive uppercase letters at the start.
	// Consume the run; if a lowercase letter follows, the last uppercase in
	// the run is actually the start of the *next* word (e.g. "APIKey" → the
	// "K" starts "Key"), so rewind one char.
	if len(s) >= 2 && isUpper(s[0]) && isUpper(s[1]) {
		i := 2
		for i < len(s) && isUpper(s[i]) {
			i++
		}
		if i == len(s) {
			return ""
		}
		return s[i-1:]
	}
	// Single-capital PascalCase word: strip until the next uppercase.
	for i := 1; i < len(s); i++ {
		if isUpper(s[i]) {
			return s[i:]
		}
	}
	return ""
}

// render emits one source file per command group, plus a master
// commands.gen.go that dispatches to them and defines shared helpers.
//
// The returned map is keyed by file basename (e.g. "commands.gen.go",
// "commands_loops.gen.go") so callers can write them into the same
// output directory.
func render(plan *Plan, groupDescriptions map[string]string) (map[string][]byte, error) {
	// Group commands by their parent group and dedupe leaf names within each.
	groups := map[string][]PlannedCommand{}
	var groupOrder []string
	for _, c := range plan.Commands {
		if _, seen := groups[c.Group]; !seen {
			groupOrder = append(groupOrder, c.Group)
		}
		groups[c.Group] = append(groups[c.Group], c)
	}
	sort.Strings(groupOrder)
	for _, g := range groupOrder {
		cmds := groups[g]
		sort.SliceStable(cmds, func(i, j int) bool { return cmds[i].Command < cmds[j].Command })
		used := map[string]int{}
		for i := range cmds {
			leaf := cmds[i].Command
			if n := used[leaf]; n > 0 {
				cmds[i].Command = fmt.Sprintf("%s-%d", leaf, n+1)
			}
			used[leaf]++
		}
		groups[g] = cmds
	}

	files := map[string][]byte{}

	// One file per group.
	for _, g := range groupOrder {
		src, err := renderGroupFile(g, groups[g], groupDescriptions[g])
		if err != nil {
			return nil, fmt.Errorf("group %s: %w", g, err)
		}
		files[groupFileName(g)] = src
	}

	// Master file: dispatcher + helpers.
	master, err := renderMasterFile(groupOrder)
	if err != nil {
		return nil, fmt.Errorf("master: %w", err)
	}
	files["commands.gen.go"] = master

	return files, nil
}

// groupFileName returns the basename for a group's generated file. Dashes in
// group names are converted to underscores so the file names are valid Go
// source identifiers for tooling that assumes snake_case.
func groupFileName(group string) string {
	return "commands_" + strings.ReplaceAll(group, "-", "_") + ".gen.go"
}

// singularAlias returns the singular form of a group name when the group name
// looks like a regular English plural (ending in "s"). It returns "" when no
// sensible singular alias exists — e.g. for "slack", or group names too short
// to strip a character from. Handles the "-ies" → "-y" pattern so e.g.
// "agent-capabilities" aliases to "agent-capability", not "agent-capabilitie".
func singularAlias(group string) string {
	if len(group) < 2 || !strings.HasSuffix(group, "s") {
		return ""
	}
	if strings.HasSuffix(group, "ies") && len(group) >= 4 {
		return group[:len(group)-3] + "y"
	}
	return group[:len(group)-1]
}

// groupRegisterFunc returns the registrar function name for a group.
func groupRegisterFunc(group string) string {
	// e.g. "api-keys" -> "registerApiKeysCommands"
	parts := strings.Split(group, "-")
	out := "register"
	for _, p := range parts {
		if p == "" {
			continue
		}
		out += strings.ToUpper(p[:1]) + p[1:]
	}
	return out + "Commands"
}

// renderGroupFile writes the file containing every command for one group.
func renderGroupFile(group string, cmds []PlannedCommand, description string) ([]byte, error) {
	// Render commands first so we can inspect whether the `api` package is
	// actually used — some groups (e.g. workers, slack) only have no-arg
	// commands and would otherwise import it unused.
	var body bytes.Buffer
	if description != "" {
		fmt.Fprintf(&body, "\t%s := app.Group(%q).Description(%q)\n",
			groupVar(group), group, description)
	} else {
		fmt.Fprintf(&body, "\t%s := app.Group(%q)\n", groupVar(group), group)
	}
	if alias := singularAlias(group); alias != "" {
		fmt.Fprintf(&body, "\t%s.Alias(%q)\n", groupVar(group), alias)
	}
	for _, c := range cmds {
		if err := renderCommand(&body, group, c); err != nil {
			return nil, err
		}
	}
	usesAPI := bytes.Contains(body.Bytes(), []byte("api."))
	usesFmt := bytes.Contains(body.Bytes(), []byte("fmt."))
	usesJSON := bytes.Contains(body.Bytes(), []byte("json."))

	var b bytes.Buffer
	fmt.Fprintf(&b, `// Code generated by mobius-cligen. DO NOT EDIT.
//
// Regenerate with:  make generate-go-cli
//
// To suppress or override a command, edit
// internal/cligen/overrides.go — never hand-edit this file.

package main

import (
`)
	stdlib := []string{}
	if usesJSON {
		stdlib = append(stdlib, "encoding/json")
	}
	if usesFmt {
		stdlib = append(stdlib, "fmt")
	}
	for _, p := range stdlib {
		fmt.Fprintf(&b, "\t%q\n", p)
	}
	if len(stdlib) > 0 {
		b.WriteString("\n")
	}
	b.WriteString("\t\"github.com/deepnoodle-ai/wonton/cli\"\n")
	if usesAPI {
		b.WriteString("\n\t\"github.com/deepnoodle-ai/mobius/mobius/api\"\n")
	}
	fmt.Fprintf(&b, `)

// %s registers every generated subcommand in the %q group.
func %s(app *cli.App) {
`, groupRegisterFunc(group), group, groupRegisterFunc(group))
	b.Write(body.Bytes())
	b.WriteString("}\n")

	src, err := format.Source(b.Bytes())
	if err != nil {
		return b.Bytes(), fmt.Errorf("format: %w", err)
	}
	return src, nil
}

// renderMasterFile writes commands.gen.go with the dispatcher and shared
// runtime helpers used by every group file.
func renderMasterFile(groupOrder []string) ([]byte, error) {
	var b bytes.Buffer
	b.WriteString(`// Code generated by mobius-cligen. DO NOT EDIT.
//
// Regenerate with:  make generate-go-cli
//
// This file is the dispatcher: it calls the registrar in each
// commands_<group>.gen.go sibling. Shared runtime helpers used by the
// generated commands also live here so each group file can stay minimal.

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/deepnoodle-ai/wonton/cli"
	"gopkg.in/yaml.v3"
)

// registerGeneratedCommands attaches every generated subcommand to app by
// delegating to the per-group registrars in the commands_<group>.gen.go files.
func registerGeneratedCommands(app *cli.App) {
`)
	for _, g := range groupOrder {
		fmt.Fprintf(&b, "\t%s(app)\n", groupRegisterFunc(g))
	}
	b.WriteString("}\n\n")
	renderHelpers(&b)

	src, err := format.Source(b.Bytes())
	if err != nil {
		return b.Bytes(), fmt.Errorf("format: %w", err)
	}
	return src, nil
}

// castPathParam wraps a Go string expression in the parameter's client type.
func castPathParam(p PathArg, expr string) string {
	if p.GoType == "" || p.GoType == "string" {
		return expr
	}
	return fmt.Sprintf("api.%s(%s)", p.GoType, expr)
}

func renderCommand(b *bytes.Buffer, group string, c PlannedCommand) error {
	fmt.Fprintf(b, "\t%s.Command(%q).\n", groupVar(group), c.Command)
	fmt.Fprintf(b, "\t\tDescription(%q).\n", c.Description)

	// Positional args. When the spec gives a parameter a description, emit a
	// full cli.Arg so the help text shows; otherwise fall back to the terser
	// Args() form.
	var positional []PathArg
	hasDesc := false
	for _, p := range c.PathParams {
		if !p.positional() {
			continue
		}
		positional = append(positional, p)
		if summarizeHelp(p.Description) != "" || p.ArgDefault != "" {
			hasDesc = true
		}
	}
	commandTail := commandTailField(c)
	switch {
	case len(positional) == 0:
		// No positional arguments.
	case !hasDesc:
		names := make([]string, len(positional))
		for i, p := range positional {
			names[i] = fmt.Sprintf("%q", p.FlagName)
		}
		fmt.Fprintf(b, "\t\tArgs(%s).\n", strings.Join(names, ", "))
	default:
		for _, p := range positional {
			desc := summarizeHelp(p.Description)
			if p.ArgDefault != "" {
				fmt.Fprintf(b, "\t\tAddArg(&cli.Arg{Name: %q, Description: %q}).\n", p.FlagName,
					strings.TrimSpace(fmt.Sprintf("%s Default `%s`.", desc, p.ArgDefault)))
			} else if desc != "" {
				fmt.Fprintf(b, "\t\tAddArg(&cli.Arg{Name: %q, Description: %q, Required: true}).\n", p.FlagName, desc)
			} else {
				fmt.Fprintf(b, "\t\tAddArg(&cli.Arg{Name: %q, Required: true}).\n", p.FlagName)
			}
		}
	}
	if commandTail != nil {
		fmt.Fprintf(b, "\t\tAddArg(&cli.Arg{Name: %q, Description: %q, Required: false, Variadic: true}).\n",
			commandTail.FlagName,
			"Command argv after --. Use this for values beginning with '-' (for example: -- sh -lc 'echo hi').")
	}

	// Flags (path parameters with a default + query + body file).
	var flags []string
	for _, p := range c.PathParams {
		if p.FlagDefault != "" {
			flags = append(flags, fmt.Sprintf(`cli.String(%q, "").Help(%q)`, p.FlagName,
				fmt.Sprintf("%s Default `%s`.", summarizeHelp(firstNonEmpty(p.Description, p.FlagName)), p.FlagDefault)))
		}
	}
	if c.QueryBlock != nil {
		for _, f := range c.QueryBlock.Fields {
			help := summarizeHelp(firstNonEmpty(f.Description, f.FlagName))
			required := ""
			if f.Required {
				help = "[required] " + help
				required = ".Required()"
			}
			switch f.Kind {
			case "string":
				flags = append(flags, fmt.Sprintf(`cli.String(%q, "").Help(%q)%s`, f.FlagName, help, required))
			case "int", "int64":
				flags = append(flags, fmt.Sprintf(`cli.Int(%q, "").Help(%q)%s`, f.FlagName, help, required))
			case "bool":
				flags = append(flags, fmt.Sprintf(`cli.Bool(%q, "").Help(%q)%s`, f.FlagName, help, required))
				if f.DefaultTrue {
					flags = append(flags, fmt.Sprintf(`cli.Bool(%q, "").Help(%q)`, negatedFlagName(f.FlagName),
						fmt.Sprintf("Turn off --%s, which the server applies by default.", f.FlagName)))
				}
			case "strings":
				flags = append(flags, fmt.Sprintf(`cli.Strings(%q, "").Help(%q)%s`, f.FlagName, help, required))
			case "time":
				flags = append(flags, fmt.Sprintf(`cli.String(%q, "").Help(%q)%s`, f.FlagName,
					help+" Accepts an RFC3339 timestamp (for example: 2026-07-22T12:00:00Z).", required))
			}
		}
	}
	if c.Body != nil {
		for _, f := range c.Body.Fields {
			if isReservedFlag(f.FlagName) {
				continue
			}
			help := summarizeHelp(firstNonEmpty(f.Description, f.FlagName))
			if acceptsTextFileInput(f) {
				help += " Accepts text, @file, or @-. Use @@ to escape a literal leading @."
			}
			if isCommandTailField(c, f) {
				help += " For values beginning with '-', use --command=<value> or argv after --."
			}
			if f.Required && !f.ServerChecked {
				help = "[required] " + help
			}
			if isTagMapField(f) {
				flags = append(flags, fmt.Sprintf(`cli.Strings(%q, "").Help(%q)`, "tag",
					"Tag in KEY=VALUE form. Repeatable."))
				continue
			}
			switch f.Kind {
			case "string":
				flags = append(flags, fmt.Sprintf(`cli.String(%q, "").Help(%q)`, f.FlagName, help))
			case "int", "int64":
				flags = append(flags, fmt.Sprintf(`cli.Int(%q, "").Help(%q)`, f.FlagName, help))
			case "bool":
				flags = append(flags, fmt.Sprintf(`cli.Bool(%q, "").Help(%q)`, f.FlagName, help))
			case "strings":
				flags = append(flags, fmt.Sprintf(`cli.Strings(%q, "").Help(%q)`, f.FlagName, help))
			case "json":
				// Suffix is short so we don't blow the line width.
				flags = append(flags, fmt.Sprintf(`cli.String(%q, "").Help(%q)`, f.FlagName,
					help+" Accepts JSON, @file, or @-."))
			}
		}
		flags = append(flags, `cli.String("file", "f").Help("Request body from a file (JSON or YAML, '-' for stdin). Flags override file contents.")`)
		flags = append(flags, `cli.Bool("dry-run", "").Help("Print the assembled request body and exit without sending it.")`)
	}
	if len(flags) > 0 {
		fmt.Fprintf(b, "\t\tFlags(\n")
		for _, f := range flags {
			fmt.Fprintf(b, "\t\t\t%s,\n", f)
		}
		fmt.Fprintf(b, "\t\t).\n")
	}

	if !c.NoAuth {
		fmt.Fprintf(b, "\t\tUse(requireAuth()).\n")
	}
	fmt.Fprintf(b, "\t\tRun(func(ctx *cli.Context) error {\n")
	fmt.Fprintf(b, "\t\t\tmc, err := clientFromContext(ctx)\n")
	fmt.Fprintf(b, "\t\t\tif err != nil { return err }\n")
	fmt.Fprintf(b, "\t\t\tclient := mc.RawClient()\n")

	// Collect path-param locals. Positional path params consume args in order.
	argIdx := 0
	for i, p := range c.PathParams {
		switch {
		case p.Fixed != "":
			fmt.Fprintf(b, "\t\t\tp%d := %s\n", i, castPathParam(p, fmt.Sprintf("%q", p.Fixed)))
		case p.FlagDefault != "":
			fmt.Fprintf(b, "\t\t\tp%d := %s\n", i, castPathParam(p, fmt.Sprintf("%q", p.FlagDefault)))
			fmt.Fprintf(b, "\t\t\tif v := ctx.String(%q); v != \"\" { p%d = %s }\n", p.FlagName, i, castPathParam(p, "v"))
		case p.ArgDefault != "":
			fmt.Fprintf(b, "\t\t\tp%d := %s\n", i, castPathParam(p, fmt.Sprintf("%q", p.ArgDefault)))
			fmt.Fprintf(b, "\t\t\tif v := ctx.Arg(%d); v != \"\" { p%d = %s }\n", argIdx, i, castPathParam(p, "v"))
			argIdx++
		case p.IsInt:
			fmt.Fprintf(b, "\t\t\tp%d, err := parseIntArg(ctx.Arg(%d), %q)\n", i, argIdx, p.FlagName)
			fmt.Fprintf(b, "\t\t\tif err != nil { return err }\n")
			argIdx++
		case p.IsInt64:
			fmt.Fprintf(b, "\t\t\tp%d, err := parseInt64Arg(ctx.Arg(%d), %q)\n", i, argIdx, p.FlagName)
			fmt.Fprintf(b, "\t\t\tif err != nil { return err }\n")
			argIdx++
		case p.GoType != "" && p.GoType != "string":
			// A path param whose spec declares an inline enum becomes a
			// DEFINED type in the generated client (type X string), not an
			// alias, so a bare string does not satisfy the signature. The
			// conversion is a no-op for aliases, so emit it uniformly.
			fmt.Fprintf(b, "\t\t\tp%d := api.%s(ctx.Arg(%d))\n", i, p.GoType, argIdx)
			argIdx++
		default:
			if p.GoType == "string" {
				fmt.Fprintf(b, "\t\t\tp%d := ctx.Arg(%d)\n", i, argIdx)
			} else {
				fmt.Fprintf(b, "\t\t\tp%d := api.%s(ctx.Arg(%d))\n", i, p.GoType, argIdx)
			}
			argIdx++
		}
	}

	// Build *api.{QueryStruct} if needed.
	if c.QueryBlock != nil {
		fmt.Fprintf(b, "\t\t\tparams := &api.%s{}\n", c.QueryBlock.TypeName)
		for _, f := range c.QueryBlock.Fields {
			cast := func(goExpr string) string {
				if isBuiltin(f.ElemType) {
					return goExpr
				}
				return fmt.Sprintf("api.%s(%s)", f.ElemType, goExpr)
			}
			switch f.Kind {
			case "string":
				if f.Required {
					fmt.Fprintf(b, "\t\t\tparams.%s = %s\n",
						f.GoField, cast(fmt.Sprintf("ctx.String(%q)", f.FlagName)))
				} else {
					fmt.Fprintf(b, "\t\t\tif ctx.IsSet(%q) { v := %s; params.%s = &v }\n",
						f.FlagName, cast(fmt.Sprintf("ctx.String(%q)", f.FlagName)), f.GoField)
				}
			case "int":
				if f.Required {
					fmt.Fprintf(b, "\t\t\tparams.%s = %s\n",
						f.GoField, cast(fmt.Sprintf("ctx.Int(%q)", f.FlagName)))
				} else {
					fmt.Fprintf(b, "\t\t\tif ctx.IsSet(%q) { v := %s; params.%s = &v }\n",
						f.FlagName, cast(fmt.Sprintf("ctx.Int(%q)", f.FlagName)), f.GoField)
				}
			case "int64":
				if f.Required {
					fmt.Fprintf(b, "\t\t\tparams.%s = %s\n",
						f.GoField, cast(fmt.Sprintf("int64(ctx.Int(%q))", f.FlagName)))
				} else {
					fmt.Fprintf(b, "\t\t\tif ctx.IsSet(%q) { v := %s; params.%s = &v }\n",
						f.FlagName, cast(fmt.Sprintf("int64(ctx.Int(%q))", f.FlagName)), f.GoField)
				}
			case "bool":
				switch {
				case f.Required:
					fmt.Fprintf(b, "\t\t\tparams.%s = ctx.Bool(%q)\n", f.GoField, f.FlagName)
				case f.DefaultTrue:
					// --no-<flag> wins over --<flag>; leaving both unset sends
					// nothing and lets the server apply its default.
					fmt.Fprintf(b, "\t\t\tif ctx.Bool(%q) { v := false; params.%s = &v } else if ctx.IsSet(%q) { v := ctx.Bool(%q); params.%s = &v }\n",
						negatedFlagName(f.FlagName), f.GoField, f.FlagName, f.FlagName, f.GoField)
				default:
					fmt.Fprintf(b, "\t\t\tif ctx.IsSet(%q) { v := ctx.Bool(%q); params.%s = &v }\n",
						f.FlagName, f.FlagName, f.GoField)
				}
			case "strings":
				if f.Required {
					emitStringSliceValue(b, "\t\t\t", "v", f.ElemType, fmt.Sprintf("ctx.Strings(%q)", f.FlagName))
					fmt.Fprintf(b, "\t\t\tparams.%s = v\n", f.GoField)
				} else {
					fmt.Fprintf(b, "\t\t\tif ctx.IsSet(%q) {\n", f.FlagName)
					emitStringSliceValue(b, "\t\t\t\t", "v", f.ElemType, fmt.Sprintf("ctx.Strings(%q)", f.FlagName))
					fmt.Fprintf(b, "\t\t\t\tparams.%s = &v\n\t\t\t}\n", f.GoField)
				}
			case "time":
				if f.Required {
					fmt.Fprintf(b, "\t\t\tv, err := parseTimeFlag(%q, ctx.String(%q))\n", f.FlagName, f.FlagName)
					fmt.Fprintf(b, "\t\t\tif err != nil { return err }\n")
					fmt.Fprintf(b, "\t\t\tparams.%s = v\n", f.GoField)
				} else {
					fmt.Fprintf(b, "\t\t\tif ctx.IsSet(%q) {\n", f.FlagName)
					fmt.Fprintf(b, "\t\t\t\tv, err := parseTimeFlag(%q, ctx.String(%q))\n", f.FlagName, f.FlagName)
					fmt.Fprintf(b, "\t\t\t\tif err != nil { return err }\n")
					fmt.Fprintf(b, "\t\t\t\tparams.%s = &v\n\t\t\t}\n", f.GoField)
				}
			}
		}
	}

	// Body decoding.
	if c.Body != nil {
		fmt.Fprintf(b, "\t\t\tvar body api.%s\n", c.Body.TypeName)
		// A required bool or list has no zero value that means "missing":
		// false and [] are real answers. Record which keys --file supplied so
		// the required-field check below can tell "omitted" from "empty".
		if needsFileKeys(c.Body) {
			fmt.Fprintf(b, "\t\t\tfileKeys, err := readJSONBodyKeys(ctx, &body)\n")
			fmt.Fprintf(b, "\t\t\tif err != nil { return err }\n")
		} else {
			fmt.Fprintf(b, "\t\t\tif err := readJSONBody(ctx, &body); err != nil { return err }\n")
		}
		// Per-field flag overrides. Flags beat file contents.
		for _, f := range c.Body.Fields {
			if isReservedFlag(f.FlagName) {
				continue
			}
			if isTagMapField(f) {
				fmt.Fprintf(b, "\t\t\tif tags, err := parseTagFlags(ctx); err != nil { return err } else if tags != nil { v := api.TagMap(tags); body.%s = &v }\n",
					f.GoField)
				continue
			}
			cast := func(goExpr string) string {
				if isBuiltin(f.ElemType) {
					return goExpr
				}
				return fmt.Sprintf("api.%s(%s)", f.ElemType, goExpr)
			}
			switch f.Kind {
			case "string":
				if acceptsTextFileInput(f) {
					fmt.Fprintf(b, "\t\t\tif ctx.IsSet(%q) {\n", f.FlagName)
					fmt.Fprintf(b, "\t\t\t\tv, err := decodeFlagText(ctx, %q, ctx.String(%q))\n", f.FlagName, f.FlagName)
					fmt.Fprintf(b, "\t\t\t\tif err != nil { return err }\n")
					if f.Required {
						fmt.Fprintf(b, "\t\t\t\tbody.%s = v\n", f.GoField)
					} else {
						fmt.Fprintf(b, "\t\t\t\tbody.%s = &v\n", f.GoField)
					}
					fmt.Fprintf(b, "\t\t\t}\n")
				} else if f.Required {
					fmt.Fprintf(b, "\t\t\tif ctx.IsSet(%q) { body.%s = %s }\n",
						f.FlagName, f.GoField, cast(fmt.Sprintf("ctx.String(%q)", f.FlagName)))
				} else {
					fmt.Fprintf(b, "\t\t\tif ctx.IsSet(%q) { v := %s; body.%s = &v }\n",
						f.FlagName, cast(fmt.Sprintf("ctx.String(%q)", f.FlagName)), f.GoField)
				}
			case "int":
				if f.Required {
					fmt.Fprintf(b, "\t\t\tif ctx.IsSet(%q) { body.%s = %s }\n",
						f.FlagName, f.GoField, cast(fmt.Sprintf("ctx.Int(%q)", f.FlagName)))
				} else {
					fmt.Fprintf(b, "\t\t\tif ctx.IsSet(%q) { v := %s; body.%s = &v }\n",
						f.FlagName, cast(fmt.Sprintf("ctx.Int(%q)", f.FlagName)), f.GoField)
				}
			case "int64":
				if f.Required {
					fmt.Fprintf(b, "\t\t\tif ctx.IsSet(%q) { body.%s = %s }\n",
						f.FlagName, f.GoField, cast(fmt.Sprintf("int64(ctx.Int(%q))", f.FlagName)))
				} else {
					fmt.Fprintf(b, "\t\t\tif ctx.IsSet(%q) { v := %s; body.%s = &v }\n",
						f.FlagName, cast(fmt.Sprintf("int64(ctx.Int(%q))", f.FlagName)), f.GoField)
				}
			case "bool":
				if f.Required {
					fmt.Fprintf(b, "\t\t\tif ctx.IsSet(%q) { body.%s = ctx.Bool(%q) }\n",
						f.FlagName, f.GoField, f.FlagName)
				} else {
					fmt.Fprintf(b, "\t\t\tif ctx.IsSet(%q) { v := ctx.Bool(%q); body.%s = &v }\n",
						f.FlagName, f.FlagName, f.GoField)
				}
			case "strings":
				fmt.Fprintf(b, "\t\t\tif ctx.IsSet(%q) {\n", f.FlagName)
				valuesExpr := fmt.Sprintf("ctx.Strings(%q)", f.FlagName)
				emitStringSliceValue(b, "\t\t\t\t", "v", f.ElemType, valuesExpr)
				if f.Required {
					fmt.Fprintf(b, "\t\t\t\tbody.%s = v\n", f.GoField)
				} else {
					fmt.Fprintf(b, "\t\t\t\tbody.%s = &v\n", f.GoField)
				}
				fmt.Fprintf(b, "\t\t\t}\n")
			case "json":
				fmt.Fprintf(b, "\t\t\tif ctx.IsSet(%q) { if err := decodeFlagJSON(ctx, %q, ctx.String(%q), &body.%s); err != nil { return err } }\n",
					f.FlagName, f.FlagName, f.FlagName, f.GoField)
			}
		}
		if commandTail != nil {
			fixedArgs := len(positional)
			fmt.Fprintf(b, "\t\t\tif ctx.NArg() > %d {\n", fixedArgs)
			fmt.Fprintf(b, "\t\t\t\tv := make([]string, 0, ctx.NArg()-%d)\n", fixedArgs)
			fmt.Fprintf(b, "\t\t\t\tif body.%s != nil { v = append(v, (*body.%s)...)}\n", commandTail.GoField, commandTail.GoField)
			fmt.Fprintf(b, "\t\t\t\tv = append(v, ctx.Args()[%d:]...)\n", fixedArgs)
			fmt.Fprintf(b, "\t\t\t\tbody.%s = &v\n", commandTail.GoField)
			fmt.Fprintf(b, "\t\t\t}\n")
		}
		// Client-side required-field check. If neither --file nor the flag set
		// the value, surface a friendly error rather than letting the server
		// reject the request.
		for _, f := range c.Body.Fields {
			if !f.Required || f.ServerChecked || isReservedFlag(f.FlagName) {
				continue
			}
			var zeroExpr string
			switch {
			case presenceChecked(f):
				zeroExpr = fmt.Sprintf("!ctx.IsSet(%q) && !fileKeys[%q]", f.FlagName, f.JSONName)
			case f.Kind == "string":
				zeroExpr = fmt.Sprintf("body.%s == \"\"", f.GoField)
			case f.Kind == "json":
				// Can't reliably zero-check an arbitrary Go value; fall back
				// to "was either --file or the flag provided".
				zeroExpr = fmt.Sprintf("ctx.String(\"file\") == \"\" && !ctx.IsSet(%q)", f.FlagName)
			default:
				continue
			}
			fmt.Fprintf(b, "\t\t\tif %s { return fmt.Errorf(\"--%s is required (or supply it via --file)\") }\n",
				zeroExpr, f.FlagName)
		}
		// No-required-field commands (typically update/patch) should reject a
		// call with no flags and no --file so a bare invocation doesn't
		// silently no-op. Skip this guard when the requestBody is optional
		// (requestBody.required: false) — there a bodyless call is a valid
		// request (e.g. `interactions cancel <id>` with no reason), so forcing
		// a flag would wrongly reject it.
		hasRequired := false
		for _, f := range c.Body.Fields {
			if f.Required && !isReservedFlag(f.FlagName) {
				hasRequired = true
				break
			}
		}
		if !hasRequired && c.Body.Required && !c.Body.AllowEmpty {
			conds := []string{`ctx.String("file") == ""`}
			for _, f := range c.Body.Fields {
				if f.Kind == "skip" || isReservedFlag(f.FlagName) {
					continue
				}
				flagName := f.FlagName
				if isTagMapField(f) {
					flagName = "tag"
				}
				conds = append(conds, fmt.Sprintf("!ctx.IsSet(%q)", flagName))
			}
			msg := "at least one flag or --file is required"
			if commandTail != nil {
				conds = append(conds, fmt.Sprintf("ctx.NArg() <= %d", len(positional)))
				msg = "at least one flag, --file, or command argv after -- is required"
			}
			if len(conds) == 1 {
				msg = "--file is required"
			}
			fmt.Fprintf(b, "\t\t\tif %s { return fmt.Errorf(%q) }\n",
				strings.Join(conds, " && "), msg)
		}
		// --dry-run: print the assembled body and exit before HTTP. Conservatively
		// redact structured fields and names commonly used for credentials. This
		// protects nested write-only values without depending on an API group name.
		var redactArgs string
		for _, f := range c.Body.Fields {
			// A timestamp is a JSON-kind flag but never carries a secret.
			if (f.Kind == "json" && f.ElemType != "time.Time") || isSensitiveFlagName(f.FlagName) {
				redactArgs += fmt.Sprintf(", %q", strings.ReplaceAll(f.FlagName, "-", "_"))
			}
		}
		fmt.Fprintf(b, "\t\t\tif ctx.Bool(\"dry-run\") { return printDryRun(ctx, body%s) }\n", redactArgs)
	}

	// Build the call argument list, matching method signature order.
	var args []string
	args = append(args, "ctx.Context()")
	pathIdx := 0
	for _, p := range c.Method.Params {
		switch {
		case strings.HasPrefix(p.Type, "*") && strings.HasSuffix(p.Type, "Params"):
			args = append(args, "params")
		case strings.HasSuffix(p.Type, "JSONRequestBody"):
			args = append(args, "body")
		default:
			args = append(args, fmt.Sprintf("p%d", pathIdx))
			pathIdx++
		}
	}
	fmt.Fprintf(b, "\t\t\tresp, err := client.%sWithResponse(%s)\n", c.Method.Name, strings.Join(args, ", "))
	fmt.Fprintf(b, "\t\t\tif err != nil { return err }\n")
	fmt.Fprintf(b, "\t\t\treturn printResponse(ctx, %q, resp.StatusCode(), resp.Body)\n", c.OperationID)
	fmt.Fprintf(b, "\t\t})\n\n")
	return nil
}

func acceptsTextFileInput(f BodyField) bool {
	return f.Kind == "string" && f.ElemType == "string" && f.FlagName == "instructions"
}

func isSensitiveFlagName(name string) bool {
	name = strings.ToLower(strings.ReplaceAll(name, "_", "-"))
	for _, fragment := range []string{"secret", "password", "token", "credential", "api-key", "private-key"} {
		if strings.Contains(name, fragment) {
			return true
		}
	}
	return name == "value" || name == "values"
}

// emitStringSliceValue declares name from a cli.Strings expression. Named
// string element types need an element-wise conversion because Go does not
// permit assigning []string directly to []MyStringEnum.
func emitStringSliceValue(b *bytes.Buffer, indent, name, sliceType, expression string) {
	itemType := strings.TrimPrefix(sliceType, "[]")
	if itemType == "string" {
		fmt.Fprintf(b, "%s%s := %s\n", indent, name, expression)
		return
	}
	fmt.Fprintf(b, "%sraw := %s\n", indent, expression)
	fmt.Fprintf(b, "%s%s := make([]api.%s, len(raw))\n", indent, name, itemType)
	fmt.Fprintf(b, "%sfor i, item := range raw { %s[i] = api.%s(item) }\n", indent, name, itemType)
}

// renderHelpers writes the runtime helpers the generated commands rely on.
func renderHelpers(b *bytes.Buffer) {
	b.WriteString(`// readJSONBody reads a request body from --file (path or '-' for stdin) and
// unmarshals it into v. JSON and YAML are both accepted; the format is
// detected from the file extension (.yaml/.yml/.json) or, for stdin and
// unknown extensions, by sniffing (JSON first, then YAML). When --file is not
// set this is a no-op so per-field flags alone can populate the body.
//
// --var KEY=VALUE substitutions (when present) are applied to the file
// contents before parsing.
func readJSONBody(ctx *cli.Context, v any) error {
	path := ctx.String("file")
	if path == "" {
		return nil
	}
	data, label, err := readBodyBytes(ctx, path)
	if err != nil {
		return err
	}
	data, err = applyVars(ctx, data)
	if err != nil {
		return err
	}
	return decodeJSONOrYAML(data, label, path, v)
}

// readJSONBodyKeys is readJSONBody that also returns the set of top-level
// keys --file supplied. Commands with a required bool or list use it,
// because a decoded false or [] cannot show whether the file set the field. The set is empty
// when --file is not set.
func readJSONBodyKeys(ctx *cli.Context, v any) (map[string]bool, error) {
	keys := map[string]bool{}
	path := ctx.String("file")
	if path == "" {
		return keys, nil
	}
	data, label, err := readBodyBytes(ctx, path)
	if err != nil {
		return nil, err
	}
	data, err = applyVars(ctx, data)
	if err != nil {
		return nil, err
	}
	if err := decodeJSONOrYAML(data, label, path, v); err != nil {
		return nil, err
	}
	var top map[string]any
	if err := decodeJSONOrYAML(data, label, path, &top); err != nil {
		return nil, err
	}
	for k := range top {
		keys[k] = true
	}
	return keys, nil
}

// decodeFlagJSON decodes a JSON-typed flag value. The value can be:
//   - bare JSON literal (e.g. {"k":"v"})
//   - "@path" to read from a file (JSON or YAML)
//   - "@-" to read from stdin
//
// --var substitutions are applied to file contents before parse.
func decodeFlagJSON(ctx *cli.Context, flag, raw string, v any) error {
	if strings.HasPrefix(raw, "@") {
		path := raw[1:]
		if path == "" {
			return cli.Errorf("--%s: expected @<path> or @-, got bare @", flag)
		}
		data, label, err := readBodyBytes(ctx, path)
		if err != nil {
			return cli.Errorf("--%s: %v", flag, err)
		}
		data, err = applyVars(ctx, data)
		if err != nil {
			return cli.Errorf("--%s: %v", flag, err)
		}
		if err := decodeJSONOrYAML(data, label, path, v); err != nil {
			return cli.Errorf("--%s: %v", flag, err)
		}
		return nil
	}
	if err := decodeStrictJSON([]byte(raw), v); err != nil {
		switch target := v.(type) {
		case **time.Time:
			parsed, parseErr := time.Parse(time.RFC3339, raw)
			if parseErr == nil {
				*target = &parsed
				return nil
			}
		case *time.Time:
			parsed, parseErr := time.Parse(time.RFC3339, raw)
			if parseErr == nil {
				*target = parsed
				return nil
			}
		}
		return cli.Errorf("--%s: invalid JSON: %v", flag, jsonErrLocation(err, []byte(raw)))
	}
	return nil
}

// decodeFlagText decodes a free-text flag value. Plain values pass through;
// @path and @- read the text from a file or stdin. @@ escapes a literal @.
func decodeFlagText(ctx *cli.Context, flag, raw string) (string, error) {
	if !strings.HasPrefix(raw, "@") {
		return raw, nil
	}
	if strings.HasPrefix(raw, "@@") {
		return raw[1:], nil
	}
	path := raw[1:]
	if path == "" {
		return "", cli.Errorf("--%s: expected @<path> or @-, got bare @", flag)
	}
	data, _, err := readBodyBytes(ctx, path)
	if err != nil {
		return "", cli.Errorf("--%s: %v", flag, err)
	}
	data, err = applyVars(ctx, data)
	if err != nil {
		return "", cli.Errorf("--%s: %v", flag, err)
	}
	return string(data), nil
}

// readBodyBytes reads from a path or "-" (stdin). The returned label is
// "json" or "yaml" when known from the extension, otherwise empty.
func readBodyBytes(ctx *cli.Context, path string) ([]byte, string, error) {
	if path == "-" {
		data, err := io.ReadAll(ctx.Stdin())
		if err != nil {
			return nil, "", fmt.Errorf("read stdin: %w", err)
		}
		return data, "", nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, "", fmt.Errorf("read %s: %w", path, err)
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".yaml", ".yml":
		return data, "yaml", nil
	case ".json":
		return data, "json", nil
	}
	return data, "", nil
}

// decodeJSONOrYAML unmarshals data into v, choosing the parser by label
// (from the file extension) or by sniffing. YAML is round-tripped through
// JSON so target types containing oneOf/union json.RawMessage fields (which
// have no yaml tags) still hydrate correctly.
func decodeJSONOrYAML(data []byte, label, path string, v any) error {
	disp := displayPath(path)
	switch label {
	case "json":
		if err := decodeStrictJSON(data, v); err != nil {
			return fmt.Errorf("parse %s: %w", disp, jsonErrLocation(err, data))
		}
		return nil
	case "yaml":
		return decodeYAMLViaJSON(data, disp, v)
	}
	if looksLikeJSON(data) {
		if err := decodeStrictJSON(data, v); err != nil {
			return fmt.Errorf("parse %s: %w", disp, jsonErrLocation(err, data))
		}
		return nil
	}
	return decodeYAMLViaJSON(data, disp, v)
}

// decodeYAMLViaJSON parses YAML into a generic structure, re-marshals it as
// JSON, and unmarshals into v. Routing through JSON makes target types whose
// oneOf/union fields carry json tags (but no yaml tags) work as expected.
func decodeYAMLViaJSON(data []byte, disp string, v any) error {
	var generic any
	if err := yaml.Unmarshal(data, &generic); err != nil {
		return fmt.Errorf("parse %s: %w", disp, err)
	}
	generic = normalizeYAMLForJSON(generic)
	jsonBytes, err := json.Marshal(generic)
	if err != nil {
		return fmt.Errorf("convert %s yaml to json: %w", disp, err)
	}
	if err := decodeStrictJSON(jsonBytes, v); err != nil {
		return fmt.Errorf("parse %s: %w", disp, err)
	}
	return nil
}

func decodeStrictJSON(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err != nil {
			return err
		}
		return errors.New("multiple JSON values are not allowed")
	}
	return nil
}

// normalizeYAMLForJSON converts map[interface{}]interface{} (produced by some
// yaml.v3 paths for nested maps) into map[string]interface{} so json.Marshal
// can encode them.
func normalizeYAMLForJSON(v any) any {
	switch x := v.(type) {
	case map[any]any:
		out := make(map[string]any, len(x))
		for k, vv := range x {
			out[fmt.Sprint(k)] = normalizeYAMLForJSON(vv)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, vv := range x {
			out[k] = normalizeYAMLForJSON(vv)
		}
		return out
	case []any:
		for i := range x {
			x[i] = normalizeYAMLForJSON(x[i])
		}
		return x
	default:
		return v
	}
}

// jsonErrLocation enriches a json error with a line:col when possible.
func jsonErrLocation(err error, data []byte) error {
	if err == nil {
		return nil
	}
	var syn *json.SyntaxError
	if errors.As(err, &syn) {
		line, col := offsetToLineCol(data, int(syn.Offset))
		return fmt.Errorf("%s (line %d, col %d)", syn.Error(), line, col)
	}
	var ute *json.UnmarshalTypeError
	if errors.As(err, &ute) {
		line, col := offsetToLineCol(data, int(ute.Offset))
		return fmt.Errorf("%s (line %d, col %d, field %q)", ute.Error(), line, col, ute.Field)
	}
	return err
}

func offsetToLineCol(data []byte, off int) (int, int) {
	if off > len(data) {
		off = len(data)
	}
	line, col := 1, 1
	for i := 0; i < off; i++ {
		if data[i] == '\n' {
			line++
			col = 1
		} else {
			col++
		}
	}
	return line, col
}

func looksLikeJSON(data []byte) bool {
	for _, c := range data {
		switch c {
		case ' ', '\t', '\n', '\r':
			continue
		case '{', '[':
			return true
		default:
			return false
		}
	}
	return false
}

func displayPath(p string) string {
	if p == "-" || p == "" {
		return "<stdin>"
	}
	return p
}

// applyVars performs ${KEY} substitution on data using --var KEY=VALUE pairs.
// Unknown keys are left intact (so loop specs with intentional ${...}
// placeholders pass through untouched). Returns data unchanged when no --var
// flag was set.
func applyVars(ctx *cli.Context, data []byte) ([]byte, error) {
	if !ctx.IsSet("var") {
		return data, nil
	}
	pairs := ctx.Strings("var")
	if len(pairs) == 0 {
		return data, nil
	}
	vars := make(map[string]string, len(pairs))
	for _, p := range pairs {
		eq := strings.IndexByte(p, '=')
		if eq <= 0 {
			return nil, cli.Errorf("--var %q: expected KEY=VALUE", p)
		}
		vars[p[:eq]] = p[eq+1:]
	}
	out := os.Expand(string(data), func(k string) string {
		if v, ok := vars[k]; ok {
			return v
		}
		return "${" + k + "}"
	})
	return []byte(out), nil
}

// printDryRun pretty-prints a request body without sending HTTP. Generated
// handlers call this when --dry-run is set, then return its result so the
// command exits 0. When redactFields is non-empty, the named top-level JSON
// fields are replaced with a redaction marker before printing so secret
// payloads never reach the terminal (used by the secrets commands). If
// redaction fails for any reason the function refuses to print and returns
// an error, since printing the unredacted body would leak the secret.
func printDryRun(ctx *cli.Context, body any, redactFields ...string) error {
	out := body
	if len(redactFields) > 0 {
		redacted, ok := redactBodyFields(body, redactFields)
		if !ok {
			return fmt.Errorf("dry-run: cannot redact secret fields %v; refusing to print request body", redactFields)
		}
		out = redacted
	}
	pretty, err := marshalForOutput(ctx, out)
	if err != nil {
		return err
	}
	ctx.Println(string(pretty))
	return nil
}

// redactBodyFields returns a JSON-shaped copy of body with the named top-level
// fields recursively redacted while preserving their JSON shape. Strings use
// a marker; numbers and booleans use zero values. Returns (nil, false)
// when body cannot be JSON-roundtripped; callers handling secret-bearing
// bodies must treat this as a hard failure rather than printing the original.
func redactBodyFields(body any, fields []string) (any, bool) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, false
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, false
	}
	for _, f := range fields {
		v, present := m[f]
		if !present {
			continue
		}
		m[f] = redactJSONValue(v)
	}
	return m, true
}

func redactJSONValue(v any) any {
	switch value := v.(type) {
	case map[string]any:
		masked := make(map[string]any, len(value))
		for key, item := range value {
			masked[key] = redactJSONValue(item)
		}
		return masked
	case []any:
		masked := make([]any, len(value))
		for i, item := range value {
			masked[i] = redactJSONValue(item)
		}
		return masked
	case nil:
		return nil
	case bool:
		return false
	case float64:
		return float64(0)
	default:
		return "***REDACTED***"
	}
}

// parseTagFlags converts repeatable --tag KEY=VALUE flags into a map. Returns
// nil when no --tag is set so callers can leave the field unset.
func parseTagFlags(ctx *cli.Context) (map[string]string, error) {
	if !ctx.IsSet("tag") {
		return nil, nil
	}
	pairs := ctx.Strings("tag")
	if len(pairs) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(pairs))
	for _, p := range pairs {
		eq := strings.IndexByte(p, '=')
		if eq <= 0 {
			return nil, cli.Errorf("--tag %q: expected KEY=VALUE", p)
		}
		out[p[:eq]] = p[eq+1:]
	}
	return out, nil
}

// printResponse renders the response body according to the --output (-o)
// global flag. The operationId lets us route to a custom per-command pretty
// renderer (registered via RegisterResponseRenderer in a hand-written
// sibling) when the resolved mode is "pretty"; machine-parseable modes
// (json, yaml, id, name) always go through the generic path so scripts get a
// stable shape. Non-2xx responses are surfaced as errors with a typed exit
// code so callers exit with a meaningful status.
func printResponse(ctx *cli.Context, opID string, status int, body []byte) error {
	if status >= 200 && status < 300 {
		if ctx.Bool("quiet") {
			return nil
		}
		return renderResponse(ctx, opID, body)
	}
	pretty := body
	if looksLikeJSON(body) {
		var tmp any
		if err := json.Unmarshal(body, &tmp); err == nil {
			if buf, err := json.MarshalIndent(tmp, "", "  "); err == nil {
				pretty = buf
			}
		}
	}
	return &cli.ExitError{Code: exitCodeForStatus(status), Message: fmt.Sprintf("HTTP %d: %s", status, string(pretty))}
}

func exitCodeForStatus(status int) int {
	switch {
	case status >= 500:
		return 4
	case status >= 400:
		return 5
	default:
		return 1
	}
}

// renderResponse writes the response body to ctx.Stdout() per --output mode.
//
// --fields, when set, projects each row down to the requested keys before
// formatting. Unknown fields are rejected with the available field list so
// scripts fail loudly on typos. In pretty mode (auto on a TTY, or explicit
// --output pretty) a registered per-operation renderer takes precedence
// over the generic shape-driven renderer — but only when --fields is unset,
// because custom renderers don't know about field projection.
func renderResponse(ctx *cli.Context, opID string, body []byte) error {
	if len(body) == 0 {
		return nil
	}
	format := strings.ToLower(ctx.String("output"))
	if format == "" || format == "auto" {
		if stdoutIsTerminal(ctx) {
			format = "pretty"
		} else {
			format = "json"
		}
	}

	fields := parseFieldsFlag(ctx)

	// Custom renderers only fire when no projection is requested — they own
	// the full shape and would lose context if we pre-projected.
	if format == "pretty" && len(fields) == 0 {
		if fn := responseRendererFor(opID); fn != nil {
			return fn(ctx, body)
		}
	}

	if !looksLikeJSON(body) {
		// Non-JSON body: write the bytes unchanged, ignore --fields. A
		// trailing newline would corrupt file content such as
		// library get-file-content --inline.
		ctx.Print(string(body))
		return nil
	}

	if len(fields) > 0 {
		// Validate up front so a bad field errors before we render
		// anything. Pretty rendering is a non-data formatter and won't
		// surface the typo otherwise.
		if err := validateFieldsInBody(body, fields); err != nil {
			return err
		}
		if format == "pretty" {
			return renderPretty(ctx, body, fields...)
		}
		projected, err := projectBody(body, fields)
		if err != nil {
			return err
		}
		return writeFormat(ctx, format, projected)
	}
	return writeFormatRaw(ctx, format, body)
}

// validateFieldsInBody rejects unknown field names against the first row of
// a list response (or the resource itself for a single object). This runs
// before rendering so typos fail loudly regardless of the chosen format.
func validateFieldsInBody(body []byte, fields []string) error {
	var raw any
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil
	}
	obj, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	if items, isList := obj["items"].([]any); isList {
		if len(items) == 0 {
			return nil
		}
		first, _ := items[0].(map[string]any)
		return validateFields(first, fields)
	}
	return validateFields(obj, fields)
}

// parseFieldsFlag returns the requested projection. wonton's Strings flag is
// already repeatable (--fields a --fields b); we additionally split each
// value on "," so --fields a,b works too.
func parseFieldsFlag(ctx *cli.Context) []string {
	if !ctx.IsSet("fields") {
		return nil
	}
	var out []string
	for _, raw := range ctx.Strings("fields") {
		for _, p := range strings.Split(raw, ",") {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
	}
	return out
}

// projectBody returns a JSON-serializable value containing only the
// requested fields. For a paginated list envelope we keep the envelope keys
// (has_more, next_cursor, …) and project items[]; for a single resource we
// project the resource itself.
//
// Returns an error naming the unknown field and listing what is available
// so callers see actionable feedback on a typo.
func projectBody(body []byte, fields []string) (any, error) {
	var raw any
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, err
	}
	obj, ok := raw.(map[string]any)
	if !ok {
		return raw, nil
	}
	if items, isList := obj["items"].([]any); isList {
		if len(items) > 0 {
			first, _ := items[0].(map[string]any)
			if err := validateFields(first, fields); err != nil {
				return nil, err
			}
		}
		projected := make([]any, len(items))
		for i, it := range items {
			row, _ := it.(map[string]any)
			projected[i] = pickFields(row, fields)
		}
		out := make(map[string]any, len(obj))
		for k, v := range obj {
			out[k] = v
		}
		out["items"] = projected
		return out, nil
	}
	if err := validateFields(obj, fields); err != nil {
		return nil, err
	}
	return pickFields(obj, fields), nil
}

// validateFields errors when any requested field is missing from sample.
// The error includes the sorted list of available fields so the user can
// fix a typo in one shot.
func validateFields(sample map[string]any, fields []string) error {
	if sample == nil {
		return nil
	}
	for _, f := range fields {
		if _, ok := sample[f]; !ok {
			available := make([]string, 0, len(sample))
			for k := range sample {
				available = append(available, k)
			}
			sort.Strings(available)
			return cli.Errorf("--fields: unknown field %q\navailable: %s", f, strings.Join(available, ", "))
		}
	}
	return nil
}

// pickFields returns a new map with only the requested keys, preserving the
// caller-specified order via an ordered map encoded as a slice of pairs.
// Since Go maps don't preserve insertion order, we round-trip through a
// linked structure: easier to just emit JSON directly with explicit order.
func pickFields(obj map[string]any, fields []string) map[string]any {
	if obj == nil {
		return nil
	}
	out := make(map[string]any, len(fields))
	for _, f := range fields {
		if v, ok := obj[f]; ok {
			out[f] = v
		}
	}
	return out
}

// writeFormat marshals an already-projected value in the chosen format.
func writeFormat(ctx *cli.Context, format string, projected any) error {
	switch format {
	case "json", "pretty":
		// Pretty falls back to JSON when --fields is set: there's no
		// reasonable "table of arbitrary projected scalars" view that beats
		// JSON for clarity, and JSON is what the user shaped.
		buf, err := json.MarshalIndent(projected, "", "  ")
		if err != nil {
			return err
		}
		ctx.Println(string(buf))
		return nil
	case "yaml":
		buf, err := yaml.Marshal(projected)
		if err != nil {
			return err
		}
		ctx.Println(strings.TrimRight(string(buf), "\n"))
		return nil
	case "text":
		return writeProjectedText(ctx, projected)
	default:
		return cli.Errorf("--output %q: expected one of auto, pretty, json, yaml, text", format)
	}
}

// writeFormatRaw formats the response without a projection. For text we
// fall back to the generic auto-picked columns (same logic as the pretty
// renderer's table).
func writeFormatRaw(ctx *cli.Context, format string, body []byte) error {
	switch format {
	case "pretty":
		return renderPretty(ctx, body)
	case "json":
		var tmp any
		if err := json.Unmarshal(body, &tmp); err != nil {
			ctx.Println(string(body))
			return nil
		}
		buf, err := json.MarshalIndent(tmp, "", "  ")
		if err != nil {
			return err
		}
		ctx.Println(string(buf))
		return nil
	case "yaml":
		var tmp any
		if err := json.Unmarshal(body, &tmp); err != nil {
			ctx.Println(string(body))
			return nil
		}
		buf, err := yaml.Marshal(tmp)
		if err != nil {
			return err
		}
		ctx.Println(strings.TrimRight(string(buf), "\n"))
		return nil
	case "text":
		return writeAutoText(ctx, body)
	default:
		return cli.Errorf("--output %q: expected one of auto, pretty, json, yaml, text", format)
	}
}

// writeProjectedText prints projected data as tab-separated rows. Lists get
// one row per item; single resources get one row. Field order matches the
// --fields flag (its argument was carried through projectBody → pickFields,
// but Go map iteration is unordered, so we re-derive order here from the
// keys present in the projected value).
func writeProjectedText(ctx *cli.Context, projected any) error {
	rows := projectedRows(projected)
	for _, row := range rows {
		// Stable column order: sort keys alphabetically. Callers who care
		// about column order should rely on -o yaml/json instead — text is
		// for ad-hoc piping.
		keys := make([]string, 0, len(row))
		for k := range row {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		cells := make([]string, len(keys))
		for i, k := range keys {
			cells[i] = fieldString(row[k])
		}
		ctx.Println(strings.Join(cells, "\t"))
	}
	return nil
}

// projectedRows extracts a flat slice of row-maps from a projected value:
// envelope → items[], resource → [resource]. Anything else returns empty.
func projectedRows(projected any) []map[string]any {
	obj, ok := projected.(map[string]any)
	if !ok {
		return nil
	}
	if items, isList := obj["items"].([]any); isList {
		out := make([]map[string]any, 0, len(items))
		for _, it := range items {
			if row, ok := it.(map[string]any); ok {
				out = append(out, row)
			}
		}
		return out
	}
	return []map[string]any{obj}
}

// writeAutoText emits tab-separated rows using the generic column picker
// when no --fields is set. Same column choice as the pretty table.
func writeAutoText(ctx *cli.Context, body []byte) error {
	var raw any
	if err := json.Unmarshal(body, &raw); err != nil {
		ctx.Println(string(body))
		return nil
	}
	obj, ok := raw.(map[string]any)
	if !ok {
		ctx.Println(string(body))
		return nil
	}
	if items, isList := obj["items"].([]any); isList {
		if len(items) == 0 {
			return nil
		}
		cols := pickColumns(items)
		for _, it := range items {
			row, _ := it.(map[string]any)
			cells := make([]string, len(cols))
			for i, c := range cols {
				cells[i] = fieldString(row[c])
			}
			ctx.Println(strings.Join(cells, "\t"))
		}
		return nil
	}
	keys := orderedKeys(obj)
	cells := make([]string, 0, len(keys))
	for _, k := range keys {
		if isScalar(obj[k]) {
			cells = append(cells, fieldString(obj[k]))
		}
	}
	ctx.Println(strings.Join(cells, "\t"))
	return nil
}

// fieldString stringifies a JSON value for tab-separated output. Nested
// objects/arrays are JSON-encoded so each row stays single-line.
func fieldString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		if x {
			return "true"
		}
		return "false"
	case json.Number:
		return string(x)
	case float64:
		if x == float64(int64(x)) {
			return fmt.Sprintf("%d", int64(x))
		}
		return fmt.Sprintf("%g", x)
	default:
		buf, err := json.Marshal(v)
		if err != nil {
			return fmt.Sprintf("%v", v)
		}
		return string(buf)
	}
}

// marshalForOutput renders an arbitrary value (typically a request body)
// according to --output. Used by --dry-run.
func marshalForOutput(ctx *cli.Context, v any) ([]byte, error) {
	mode := strings.ToLower(ctx.String("output"))
	if mode == "yaml" {
		return yaml.Marshal(v)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// parseIntArg parses a positional int argument, returning a friendly error
// when the value is not a valid integer.
func parseIntArg(s, name string) (int, error) {
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("invalid %s: %q is not an integer", name, s)
	}
	return n, nil
}

// parseInt64Arg parses a positional int64 argument, returning a friendly error
// when the value is not a valid integer.
func parseInt64Arg(s, name string) (int64, error) {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid %s: %q is not an integer", name, s)
	}
	if n < 1 {
		return 0, fmt.Errorf("invalid %s: %q must be a positive integer", name, s)
	}
	return n, nil
}

// parseTimeFlag parses an RFC3339 timestamp flag value, returning a friendly
// error when the value is not a valid timestamp.
func parseTimeFlag(name, s string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid %s: %q is not an RFC3339 timestamp", name, s)
	}
	return t, nil
}
`)
}
