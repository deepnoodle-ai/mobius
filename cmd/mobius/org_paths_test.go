package main

// The API names the organization, and sometimes a wildcard routine, in the
// path. These tests pin what the user types to what the command requests, so
// a path parameter never turns into a new argument unnoticed.

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/deepnoodle-ai/wonton/assert"
	"github.com/deepnoodle-ai/wonton/cli"
)

func TestCommandsFillPathParametersForTheUser(t *testing.T) {
	for _, tc := range []struct {
		args string
		want string
	}{
		{"principals list", "GET /v1/orgs/current/principals"},
		{"principals get principal_1", "GET /v1/orgs/current/principals/principal_1"},
		{"roles get role_1", "GET /v1/orgs/current/roles/role_1"},
		{"roles delete-assignment ra_1", "DELETE /v1/orgs/current/role-assignments/ra_1"},
		{"api-keys delete key_1", "DELETE /v1/orgs/current/api-keys/key_1"},
		{"actions get-invocation job_1", "GET /v1/orgs/current/action-invocations/job_1"},
		{"organizations get-context org_1", "GET /v1/orgs/org_1/context"},
		{"routines list-occurrences", "GET /v1/routines/-/occurrences"},
		{"routines list-occurrences --routine-id rtn_1", "GET /v1/routines/rtn_1/occurrences"},
		{"routines get-occurrence occ_1", "GET /v1/routines/-/occurrences/occ_1"},
		{"routines mark-read rtn_1", "PATCH /v1/routines/rtn_1/read-state"},
		{"sessions mark-read sess_1", "PATCH /v1/sessions/sess_1/read-state"},
	} {
		t.Run(tc.args, func(t *testing.T) {
			var got string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got = r.Method + " " + r.URL.Path
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{}`))
			}))
			defer srv.Close()

			args := append(strings.Fields(tc.args), "--api-url", srv.URL, "--api-key", "mbx_test")
			result := newApp().Test(t, cli.TestArgs(args...))
			assert.Equal(t, tc.want, got, "err: %v\nstderr: %s", result.Err, result.Stderr)
		})
	}
}

func TestSkillsMoveSendsOnlyTheProject(t *testing.T) {
	var request, body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		request, body = r.Method+" "+r.URL.Path, string(raw)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(skillResponse))
	}))
	defer srv.Close()
	auth := []string{"--api-url", srv.URL, "--api-key", "mbx_test"}

	result := newApp().Test(t, cli.TestArgs(append([]string{"skills", "move", "skill_1", "--project-id", ""}, auth...)...))
	assert.True(t, result.Success(), "move failed: %v\nstderr: %s", result.Err, result.Stderr)
	assert.Equal(t, "PATCH /v1/skills/skill_1", request)
	assert.Equal(t, `{"project_id":""}`, body)

	request = ""
	result = newApp().Test(t, cli.TestArgs(append([]string{"skills", "move", "skill_1"}, auth...)...))
	assert.False(t, result.Success())
	assert.Equal(t, "", request, "a move without a project must not reach the server")
}
