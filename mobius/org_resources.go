package mobius

import (
	"context"
	"fmt"
	"net/http"

	"github.com/deepnoodle-ai/mobius/mobius/api"
)

// currentOrg is the org_id path value that means the caller's active
// organization, the one the API key belongs to.
const currentOrg api.OrgPathParam = "current"

// ListInteractionsOptions filters and paginates org interactions.
type ListInteractionsOptions struct {
	Status       api.InteractionStatus
	Kind         api.InteractionKind
	SessionID    string
	TargetUserID string
	Inbox        bool
	Cursor       string
	Limit        int
}

// ListPrincipalsOptions filters and paginates org machine principals.
type ListPrincipalsOptions struct {
	Kind            api.PrincipalKind
	IncludeDisabled bool
	Cursor          string
	Limit           int
}

// ListRoleAssignmentsOptions filters org role assignments.
type ListRoleAssignmentsOptions struct {
	PrincipalID string
	RoleID      string
}

// ListRolesOptions paginates org roles.
type ListRolesOptions struct {
	Cursor string
	Limit  int
}

// ListInteractions returns org interactions, including session-scoped ones.
func (c *Client) ListInteractions(ctx context.Context, opts *ListInteractionsOptions) (*api.InteractionListResponse, error) {
	resp, err := c.ac.ListInteractionsWithResponse(ctx, listInteractionsParams(opts))
	if err != nil {
		return nil, fmt.Errorf("mobius: list interactions: %w", err)
	}
	if resp.JSON200 == nil {
		return nil, unexpectedResourceStatus("list interactions", resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200, nil
}

// ListOrgPermissions returns the assignable permission catalog.
func (c *Client) ListOrgPermissions(ctx context.Context) (*api.PermissionCatalogResponse, error) {
	resp, err := c.ac.ListOrgPermissionsWithResponse(ctx)
	if err != nil {
		return nil, fmt.Errorf("mobius: list org permissions: %w", err)
	}
	if resp.JSON200 == nil {
		return nil, unexpectedResourceStatus("list org permissions", resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200, nil
}

// ListPrincipals returns a page of org machine principals.
func (c *Client) ListPrincipals(ctx context.Context, opts *ListPrincipalsOptions) (*api.PrincipalListResponse, error) {
	resp, err := c.ac.ListPrincipalsWithResponse(ctx, currentOrg, listPrincipalsParams(opts))
	if err != nil {
		return nil, fmt.Errorf("mobius: list principals: %w", err)
	}
	if resp.JSON200 == nil {
		return nil, unexpectedResourceStatus("list principals", resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200, nil
}

// CreatePrincipal creates an org machine principal.
func (c *Client) CreatePrincipal(ctx context.Context, req api.CreatePrincipalRequest) (*api.Principal, error) {
	resp, err := c.ac.CreatePrincipalWithResponse(ctx, currentOrg, req)
	if err != nil {
		return nil, fmt.Errorf("mobius: create principal: %w", err)
	}
	if resp.JSON201 == nil {
		return nil, unexpectedResourceStatus("create principal", resp.HTTPResponse, resp.Body)
	}
	return resp.JSON201, nil
}

// GetPrincipal returns an org machine principal by ID.
func (c *Client) GetPrincipal(ctx context.Context, id string) (*api.Principal, error) {
	resp, err := c.ac.GetPrincipalWithResponse(ctx, currentOrg, api.PrincipalPathParam(id))
	if err != nil {
		return nil, fmt.Errorf("mobius: get principal: %w", err)
	}
	if resp.JSON200 == nil {
		return nil, unexpectedResourceStatus("get principal", resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200, nil
}

// UpdatePrincipal updates an org machine principal by ID.
func (c *Client) UpdatePrincipal(ctx context.Context, id string, req api.UpdatePrincipalRequest) (*api.Principal, error) {
	resp, err := c.ac.UpdatePrincipalWithResponse(ctx, currentOrg, api.PrincipalPathParam(id), req)
	if err != nil {
		return nil, fmt.Errorf("mobius: update principal: %w", err)
	}
	if resp.JSON200 == nil {
		return nil, unexpectedResourceStatus("update principal", resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200, nil
}

// DeletePrincipal archives an org machine principal by ID.
func (c *Client) DeletePrincipal(ctx context.Context, id string) error {
	resp, err := c.ac.DeletePrincipalWithResponse(ctx, currentOrg, api.PrincipalPathParam(id))
	if err != nil {
		return fmt.Errorf("mobius: delete principal: %w", err)
	}
	if resp.StatusCode() != http.StatusNoContent {
		return unexpectedResourceStatus("delete principal", resp.HTTPResponse, resp.Body)
	}
	return nil
}

// ListRoles returns org roles.
func (c *Client) ListRoles(ctx context.Context, opts *ListRolesOptions) (*api.RoleListResponse, error) {
	resp, err := c.ac.ListRolesWithResponse(ctx, currentOrg, listRolesParams(opts))
	if err != nil {
		return nil, fmt.Errorf("mobius: list roles: %w", err)
	}
	if resp.JSON200 == nil {
		return nil, unexpectedResourceStatus("list roles", resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200, nil
}

// CreateRole creates an org role.
func (c *Client) CreateRole(ctx context.Context, req api.CreateRoleRequest) (*api.Role, error) {
	resp, err := c.ac.CreateRoleWithResponse(ctx, currentOrg, req)
	if err != nil {
		return nil, fmt.Errorf("mobius: create role: %w", err)
	}
	if resp.JSON201 == nil {
		return nil, unexpectedResourceStatus("create role", resp.HTTPResponse, resp.Body)
	}
	return resp.JSON201, nil
}

// GetRole returns an org role by ID.
func (c *Client) GetRole(ctx context.Context, id string) (*api.Role, error) {
	resp, err := c.ac.GetRoleWithResponse(ctx, currentOrg, api.RolePathParam(id))
	if err != nil {
		return nil, fmt.Errorf("mobius: get role: %w", err)
	}
	if resp.JSON200 == nil {
		return nil, unexpectedResourceStatus("get role", resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200, nil
}

// UpdateRole updates an org role by ID.
func (c *Client) UpdateRole(ctx context.Context, id string, req api.UpdateRoleRequest) (*api.Role, error) {
	resp, err := c.ac.UpdateRoleWithResponse(ctx, currentOrg, api.RolePathParam(id), req)
	if err != nil {
		return nil, fmt.Errorf("mobius: update role: %w", err)
	}
	if resp.JSON200 == nil {
		return nil, unexpectedResourceStatus("update role", resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200, nil
}

// DeleteRole deletes an org role by ID.
func (c *Client) DeleteRole(ctx context.Context, id string) error {
	resp, err := c.ac.DeleteRoleWithResponse(ctx, currentOrg, api.RolePathParam(id))
	if err != nil {
		return fmt.Errorf("mobius: delete role: %w", err)
	}
	if resp.StatusCode() != http.StatusNoContent {
		return unexpectedResourceStatus("delete role", resp.HTTPResponse, resp.Body)
	}
	return nil
}

// ListRoleAssignments lists every org role assignment that matches opts,
// following pages until the server reports none left. opts may be nil.
func (c *Client) ListRoleAssignments(ctx context.Context, opts *ListRoleAssignmentsOptions) (*api.RoleAssignmentListResponse, error) {
	all := &api.RoleAssignmentListResponse{Items: []api.RoleAssignment{}}
	params := listRoleAssignmentsParams(opts)
	for {
		resp, err := c.ac.ListRoleAssignmentsWithResponse(ctx, currentOrg, params)
		if err != nil {
			return nil, fmt.Errorf("mobius: list role assignments: %w", err)
		}
		if resp.JSON200 == nil {
			return nil, unexpectedResourceStatus("list role assignments", resp.HTTPResponse, resp.Body)
		}
		all.Items = append(all.Items, resp.JSON200.Items...)
		next := resp.JSON200.NextCursor
		if next == nil || *next == "" {
			return all, nil
		}
		params.Cursor = next
	}
}

// CreateRoleAssignment assigns an org role to a principal.
func (c *Client) CreateRoleAssignment(ctx context.Context, req api.CreateRoleAssignmentRequest) (*api.RoleAssignment, error) {
	resp, err := c.ac.CreateRoleAssignmentWithResponse(ctx, currentOrg, req)
	if err != nil {
		return nil, fmt.Errorf("mobius: create role assignment: %w", err)
	}
	if resp.JSON201 == nil {
		return nil, unexpectedResourceStatus("create role assignment", resp.HTTPResponse, resp.Body)
	}
	return resp.JSON201, nil
}

// DeleteRoleAssignment deletes an org role assignment by ID.
func (c *Client) DeleteRoleAssignment(ctx context.Context, id string) error {
	resp, err := c.ac.DeleteRoleAssignmentWithResponse(ctx, currentOrg, api.RoleAssignmentPathParam(id))
	if err != nil {
		return fmt.Errorf("mobius: delete role assignment: %w", err)
	}
	if resp.StatusCode() != http.StatusNoContent {
		return unexpectedResourceStatus("delete role assignment", resp.HTTPResponse, resp.Body)
	}
	return nil
}

func listInteractionsParams(opts *ListInteractionsOptions) *api.ListInteractionsParams {
	params := &api.ListInteractionsParams{}
	if opts == nil {
		return params
	}
	if opts.Status != "" {
		params.Status = &opts.Status
	}
	if opts.Kind != "" {
		params.Kind = &opts.Kind
	}
	if opts.SessionID != "" {
		params.SessionId = &opts.SessionID
	}
	if opts.TargetUserID != "" {
		params.TargetUserId = &opts.TargetUserID
	}
	if opts.Inbox {
		params.Inbox = &opts.Inbox
	}
	if opts.Cursor != "" {
		params.Cursor = &opts.Cursor
	}
	if opts.Limit > 0 {
		params.Limit = &opts.Limit
	}
	return params
}

func listPrincipalsParams(opts *ListPrincipalsOptions) *api.ListPrincipalsParams {
	params := &api.ListPrincipalsParams{}
	if opts == nil {
		return params
	}
	if opts.Kind != "" {
		params.Kind = &opts.Kind
	}
	if opts.IncludeDisabled {
		params.IncludeDisabled = &opts.IncludeDisabled
	}
	if opts.Cursor != "" {
		params.Cursor = &opts.Cursor
	}
	if opts.Limit > 0 {
		params.Limit = &opts.Limit
	}
	return params
}

func listRoleAssignmentsParams(opts *ListRoleAssignmentsOptions) *api.ListRoleAssignmentsParams {
	params := &api.ListRoleAssignmentsParams{}
	if opts == nil {
		return params
	}
	if opts.PrincipalID != "" {
		params.PrincipalId = &opts.PrincipalID
	}
	if opts.RoleID != "" {
		params.RoleId = &opts.RoleID
	}
	return params
}

func listRolesParams(opts *ListRolesOptions) *api.ListRolesParams {
	params := &api.ListRolesParams{}
	if opts == nil {
		return params
	}
	if opts.Cursor != "" {
		params.Cursor = &opts.Cursor
	}
	if opts.Limit > 0 {
		params.Limit = &opts.Limit
	}
	return params
}

func unexpectedResourceStatus(op string, response *http.Response, body []byte) error {
	if response == nil {
		return fmt.Errorf("mobius: %s: missing HTTP response", op)
	}
	return unexpectedAPIStatus(op, response.StatusCode, response.Status, response.Header, body)
}
