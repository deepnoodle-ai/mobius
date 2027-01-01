package main

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/deepnoodle-ai/wonton/assert"
)

func TestEmitStringSliceValue(t *testing.T) {
	t.Run("built in string", func(t *testing.T) {
		var b bytes.Buffer
		emitStringSliceValue(&b, "\t", "v", "[]string", `ctx.Strings("status")`)
		if got, want := b.String(), "\tv := ctx.Strings(\"status\")\n"; got != want {
			t.Fatalf("unexpected output:\n%s\nwant:\n%s", got, want)
		}
	})

	t.Run("named string enum", func(t *testing.T) {
		var b bytes.Buffer
		emitStringSliceValue(&b, "\t", "v", "[]SessionNudgeStatus", `ctx.Strings("status")`)
		got := b.String()
		for _, want := range []string{
			`raw := ctx.Strings("status")`,
			`v := make([]api.SessionNudgeStatus, len(raw))`,
			`for i, item := range raw { v[i] = api.SessionNudgeStatus(item) }`,
		} {
			if !strings.Contains(got, want) {
				t.Fatalf("output %q does not contain %q", got, want)
			}
		}
	})
}

func TestInt64PathParamsAreSupported(t *testing.T) {
	if !isSimplePathParam("int64", &ClientInfo{}) {
		t.Fatal("int64 path parameter was not classified as a supported positional argument")
	}
}

func TestNamedStringPathParamsAreCastToGeneratedType(t *testing.T) {
	var b bytes.Buffer
	err := renderCommand(&b, "resources", PlannedCommand{
		OperationID: "transitionResourceOwnership",
		Command:     "transition-ownership",
		Description: "Change resource ownership",
		Method: &Method{Params: []Param{
			{Name: "resourceType", Type: "TransitionResourceOwnershipParamsResourceType"},
		}},
		PathParams: []PathArg{{
			GoName: "resourceType", FlagName: "resource-type", GoType: "TransitionResourceOwnershipParamsResourceType",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := `p0 := api.TransitionResourceOwnershipParamsResourceType(ctx.Arg(0))`
	if !strings.Contains(b.String(), want) {
		t.Fatalf("generated command does not contain %q:\n%s", want, b.String())
	}
}

func TestRequiredNamedStringQueryParamsBecomeRequiredFlags(t *testing.T) {
	client := &ClientInfo{TypeAliases: map[string]string{"AgentVisibility": "string"}}
	field := resolveQueryField(FieldInfo{
		GoName:  "Visibility",
		Type:    "AgentVisibility",
		JSONTag: "visibility",
		Doc:     "The visibility being considered.",
	}, client)
	if field.Kind != "string" || !field.Required || field.Description != "The visibility being considered." {
		t.Fatalf("query field = %#v, want required string", field)
	}

	var b bytes.Buffer
	err := renderCommand(&b, "agents", PlannedCommand{
		OperationID: "previewAgentVisibilityChange",
		Command:     "preview-visibility-change",
		Description: "Preview an agent visibility change",
		Method: &Method{
			Name: "PreviewAgentVisibilityChange",
			Params: []Param{{
				Name: "params",
				Type: "*PreviewAgentVisibilityChangeParams",
			}},
		},
		QueryBlock: &QueryBlock{
			TypeName: "PreviewAgentVisibilityChangeParams",
			Fields:   []QueryField{field},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	generated := b.String()
	for _, want := range []string{
		`cli.String("visibility", "").Help("[required] The visibility being considered.").Required()`,
		`params.Visibility = api.AgentVisibility(ctx.String("visibility"))`,
	} {
		if !strings.Contains(generated, want) {
			t.Fatalf("generated command does not contain %q:\n%s", want, generated)
		}
	}
}

func TestSensitiveDryRunFieldDetection(t *testing.T) {
	for _, name := range []string{"signing-secret", "api-key", "access-token", "values"} {
		if !isSensitiveFlagName(name) {
			t.Fatalf("%q should be redacted", name)
		}
	}
	if isSensitiveFlagName("description") {
		t.Fatal("ordinary descriptions should remain visible")
	}
}

func TestGeneratedIntegerParsersUseStrictParsing(t *testing.T) {
	src, err := renderMasterFile(nil)
	if err != nil {
		t.Fatal(err)
	}
	generated := string(src)
	for _, want := range []string{
		`strconv.Atoi(s)`,
		`strconv.ParseInt(s, 10, 64)`,
		`if n < 1`,
	} {
		if !strings.Contains(generated, want) {
			t.Fatalf("generated runtime does not contain %q", want)
		}
	}
	if strings.Contains(generated, `fmt.Sscanf`) {
		t.Fatal("generated runtime still accepts numeric prefixes with fmt.Sscanf")
	}
}

func TestGeneratedRuntimeHardensRequestInputs(t *testing.T) {
	src, err := renderMasterFile(nil)
	if err != nil {
		t.Fatal(err)
	}
	generated := string(src)
	for _, want := range []string{
		`dec.DisallowUnknownFields()`,
		`func decodeFlagText(`,
	} {
		if !strings.Contains(generated, want) {
			t.Fatalf("generated runtime does not contain %q", want)
		}
	}
}

func TestGeneratedCommandsOptIntoTextFiles(t *testing.T) {
	if !acceptsTextFileInput(BodyField{Kind: "string", ElemType: "string", FlagName: "instructions"}) {
		t.Fatal("instructions should accept @file text input")
	}
}

func TestBooleanQueryParamsDefaultingTrueGetANegatedFlag(t *testing.T) {
	var b bytes.Buffer
	err := renderCommand(&b, "artifacts", PlannedCommand{
		OperationID: "listArtifacts",
		Command:     "list",
		Description: "List artifacts",
		Method:      &Method{Name: "ListArtifacts", Params: []Param{{Name: "params", Type: "*ListArtifactsParams"}}},
		QueryBlock: &QueryBlock{TypeName: "ListArtifactsParams", Fields: []QueryField{{
			GoField:     "Recursive",
			FlagName:    "recursive",
			Description: "Include files in subfolders of `folder`.",
			ElemType:    "bool",
			Kind:        "bool",
			DefaultTrue: true,
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`cli.Bool("no-recursive", "")`,
		`if ctx.Bool("no-recursive") {`,
		`} else if ctx.IsSet("recursive") {`,
	} {
		if !strings.Contains(b.String(), want) {
			t.Fatalf("generated command does not contain %q:\n%s", want, b.String())
		}
	}
}

func TestBooleanQueryParamsWithoutATrueDefaultStaySingleFlags(t *testing.T) {
	var b bytes.Buffer
	err := renderCommand(&b, "artifacts", PlannedCommand{
		OperationID: "listArtifacts",
		Command:     "list",
		Description: "List artifacts",
		Method:      &Method{Name: "ListArtifacts", Params: []Param{{Name: "params", Type: "*ListArtifactsParams"}}},
		QueryBlock: &QueryBlock{TypeName: "ListArtifactsParams", Fields: []QueryField{{
			GoField:  "LatestOnly",
			FlagName: "latest-only",
			ElemType: "bool",
			Kind:     "bool",
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(b.String(), "no-latest-only") {
		t.Fatalf("unexpected negated flag:\n%s", b.String())
	}
}

// summarizeHelp keeps the whole first paragraph: a cut drops constraints such
// as the last enum value or a deprecation note.
func TestSummarizeHelpKeepsFirstParagraph(t *testing.T) {
	long := strings.Repeat("Words that explain the flag. ", 12) + "`writes` asks before any write."
	assert.Equal(t, long, summarizeHelp(long+"\n\nDetail for the docs only."))
	assert.Equal(t, "one line", summarizeHelp("  one\n   line  "))
}

func TestNoAuthOperationsSkipRequireAuth(t *testing.T) {
	render := func(noAuth bool) string {
		var b bytes.Buffer
		err := renderCommand(&b, "external-agents", PlannedCommand{
			OperationID: "connectExternalAgent",
			Command:     "connect",
			Description: "Connect an external agent with a pairing code",
			NoAuth:      noAuth,
			Method:      &Method{},
		})
		if err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	if strings.Contains(render(true), "requireAuth()") {
		t.Fatal("a `security: []` operation must not require a stored login")
	}
	if !strings.Contains(render(false), "requireAuth()") {
		t.Fatal("an authenticated operation must require a login")
	}
}

func TestParseSpecReadsEmptySecurityAsNoAuth(t *testing.T) {
	path := t.TempDir() + "/openapi.yaml"
	spec := `paths:
  /v1/external-agents/connect:
    post:
      operationId: connectExternalAgent
      security: []
  /v1/channels/{channel_id}:
    get:
      operationId: getChannel
`
	if err := os.WriteFile(path, []byte(spec), 0o600); err != nil {
		t.Fatal(err)
	}
	ops, err := parseSpec(path)
	if err != nil {
		t.Fatal(err)
	}
	if !ops["connectExternalAgent"].NoAuth {
		t.Fatal("security: [] should parse as NoAuth")
	}
	if ops["getChannel"].NoAuth {
		t.Fatal("an operation without security should keep the default auth")
	}
}

// A required bool or integer has no "missing" zero value, so the command
// checks that the flag or the --file body set it instead of sending false or
// 0. A server-checked field gets no check and no [required] mark.
func TestRequiredZeroValuesCheckPresence(t *testing.T) {
	var b bytes.Buffer
	err := renderCommand(&b, "agents", PlannedCommand{
		OperationID: "setFlag",
		Command:     "set-flag",
		Description: "Set flag",
		Method:      &Method{Name: "SetFlag", Params: []Param{{Name: "body", Type: "SetFlagJSONRequestBody"}}},
		Body: &BodyArg{GoName: "body", TypeName: "SetFlagJSONRequestBody", Required: true, Fields: []BodyField{
			{GoField: "Manager", FlagName: "manager", JSONName: "manager", ElemType: "bool", Kind: "bool", Required: true},
			{GoField: "Revision", FlagName: "revision", JSONName: "revision", ElemType: "int64", Kind: "int64", Required: true},
			{GoField: "Body", FlagName: "body", JSONName: "body", ElemType: "string", Kind: "string", Required: true,
				ServerChecked: true, Description: "Text"},
		}},
	})
	assert.NoError(t, err)
	got := b.String()
	assert.Contains(t, got, `fileKeys, err := readJSONBodyKeys(ctx, &body)`)
	assert.Contains(t, got, `if !ctx.IsSet("manager") && !fileKeys["manager"] {`)
	assert.Contains(t, got, `if !ctx.IsSet("revision") && !fileKeys["revision"] {`)
	assert.NotContains(t, got, `body.Revision == 0`)
	assert.NotContains(t, got, `--body is required`)
	assert.NotContains(t, got, `[required] Text`)
}

// A required string whose empty value is real (EmptyOK) is checked for key
// presence, so `--new-path ""` reaches the server. Other required strings
// keep the zero-value check.
func TestRequiredStringEmptyOKChecksPresence(t *testing.T) {
	var b bytes.Buffer
	err := renderCommand(&b, "library", PlannedCommand{
		OperationID: "moveLibraryFolder",
		Command:     "move-folder",
		Description: "Move library folder",
		Method:      &Method{Name: "MoveLibraryFolder", Params: []Param{{Name: "body", Type: "MoveLibraryFolderJSONRequestBody"}}},
		Body: &BodyArg{GoName: "body", TypeName: "MoveLibraryFolderJSONRequestBody", Required: true, Fields: []BodyField{
			{GoField: "NewPath", FlagName: "new-path", JSONName: "new_path", ElemType: "string", Kind: "string", Required: true, EmptyOK: true},
			{GoField: "Path", FlagName: "path", JSONName: "path", ElemType: "string", Kind: "string", Required: true},
		}},
	})
	assert.NoError(t, err)
	got := b.String()
	assert.Contains(t, got, `fileKeys, err := readJSONBodyKeys(ctx, &body)`)
	assert.Contains(t, got, `if !ctx.IsSet("new-path") && !fileKeys["new_path"] {`)
	assert.Contains(t, got, `if body.Path == "" {`)
	assert.NotContains(t, got, `if body.NewPath == "" {`)
}

// org_id is sent for the user everywhere except in the organizations group,
// and a path parameter with a default becomes an optional flag. The arguments
// that remain keep their positions.
func TestPathParametersFilledForTheUser(t *testing.T) {
	plan := func(opID, tag string, params []Param, ov Override) string {
		name := strings.ToUpper(opID[:1]) + opID[1:]
		p, warns := buildPlan(
			&ClientInfo{
				Methods:     map[string]*Method{name: {Name: name, Params: params}},
				TypeAliases: map[string]string{"OrgPathParam": "string", "RoleIDOrAny": "string"},
			},
			map[string]*SpecOp{opID: {OperationID: opID, Tag: tag, Summary: "Summary"}},
			map[string]Override{opID: ov},
		)
		assert.Equal(t, 0, len(warns), "warnings: %v", warns)
		var b bytes.Buffer
		assert.NoError(t, renderCommand(&b, tag, p.Commands[0]))
		return b.String()
	}
	params := []Param{{Name: "orgId", Type: "OrgPathParam"}, {Name: "roleId", Type: "RoleIDOrAny"}, {Name: "key", Type: "string"}}

	got := plan("getRole", "roles", params, Override{PathFlags: map[string]string{"role_id": "-"}})
	assert.Contains(t, got, `p0 := api.OrgPathParam("current")`)
	assert.Contains(t, got, `cli.String("role-id", "")`)
	assert.Contains(t, got, `p1 := api.RoleIDOrAny("-")`)
	assert.Contains(t, got, `if v := ctx.String("role-id"); v != "" { p1 = api.RoleIDOrAny(v) }`)
	assert.Contains(t, got, `Args("key")`)
	assert.Contains(t, got, `p2 := ctx.Arg(0)`)
	assert.NotContains(t, got, `"org-id"`)

	got = plan("getOrg", "organizations", params[:1], Override{ArgDefaults: map[string]string{"org_id": "current"}})
	assert.Contains(t, got, `p0 := api.OrgPathParam("current")`)
	assert.Contains(t, got, `if v := ctx.Arg(0); v != "" { p0 = api.OrgPathParam(v) }`)
	assert.NotContains(t, got, `Required: true`)

	got = plan("getOrgContext", "organizations", params[:1], Override{})
	assert.Contains(t, got, `Args("org-id")`)
	assert.Contains(t, got, `p0 := api.OrgPathParam(ctx.Arg(0))`)
}
