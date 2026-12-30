package mobius

import (
	"context"
	"io"
	"net/http"
	"testing"

	"github.com/deepnoodle-ai/mobius/mobius/api"
	"github.com/deepnoodle-ai/wonton/assert"
)

func TestOrgResourceListHelpers(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/interactions":
			assert.Equal(t, r.URL.Query().Get("session_id"), "sess_1")
			assert.Equal(t, r.URL.Query().Get("status"), "pending")
			assert.Equal(t, r.URL.Query().Get("inbox"), "true")
			_, _ = io.WriteString(w, `{"items":[],"has_more":false}`)
		case "/v1/catalog/permissions":
			_, _ = io.WriteString(w, `{"items":[],"presets":[],"action_groups":[]}`)
		case "/v1/orgs/current/principals":
			assert.Equal(t, r.URL.Query().Get("kind"), "service")
			assert.Equal(t, r.URL.Query().Get("include_disabled"), "true")
			assert.Equal(t, r.URL.Query().Get("cursor"), "principal_cursor")
			_, _ = io.WriteString(w, `{"items":[]}`)
		case "/v1/orgs/current/roles":
			assert.Equal(t, r.URL.Query().Get("cursor"), "role_cursor")
			_, _ = io.WriteString(w, `{"items":[],"has_more":false}`)
		case "/v1/orgs/current/role-assignments":
			assert.Equal(t, r.URL.Query().Get("principal_id"), "principal_1")
			if r.URL.Query().Get("cursor") == "" {
				_, _ = io.WriteString(w, `{"items":[{"id":"ra_1"}],"has_more":true,"next_cursor":"c2"}`)
				return
			}
			assert.Equal(t, r.URL.Query().Get("cursor"), "c2")
			_, _ = io.WriteString(w, `{"items":[{"id":"ra_2"}],"has_more":false,"next_cursor":null}`)
		default:
			http.NotFound(w, r)
		}
	})
	c, srv := newTestClient(t, h)
	defer srv.Close()
	ctx := context.Background()

	interactions, err := c.ListInteractions(ctx, &ListInteractionsOptions{
		Status:    api.InteractionStatus("pending"),
		SessionID: "sess_1",
		Inbox:     true,
	})
	assert.NoError(t, err)
	assert.Equal(t, len(interactions.Items), 0)

	permissions, err := c.ListOrgPermissions(ctx)
	assert.NoError(t, err)
	assert.Equal(t, len(permissions.Items), 0)

	principals, err := c.ListPrincipals(ctx, &ListPrincipalsOptions{
		Kind:            api.PrincipalKind("service"),
		IncludeDisabled: true,
		Cursor:          "principal_cursor",
	})
	assert.NoError(t, err)
	assert.Equal(t, len(principals.Items), 0)

	roles, err := c.ListRoles(ctx, &ListRolesOptions{Cursor: "role_cursor"})
	assert.NoError(t, err)
	assert.Equal(t, len(roles.Items), 0)

	assignments, err := c.ListRoleAssignments(ctx, &ListRoleAssignmentsOptions{PrincipalID: "principal_1"})
	assert.NoError(t, err)
	assert.Equal(t, len(assignments.Items), 2)
}
