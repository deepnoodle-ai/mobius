package mobius

import (
	"context"
	"fmt"
	"net/http"

	"github.com/deepnoodle-ai/mobius/mobius/api"
)

// ListSkillsOptions filters [Client.ListSkills].
type ListSkillsOptions struct {
	// ProjectID lists this project's skills instead of the organization's.
	ProjectID string
}

// ListSkills lists every skill visible to the caller, following pages until
// the server reports none left. opts may be nil.
func (c *Client) ListSkills(ctx context.Context, opts *ListSkillsOptions) (*api.SkillListResponse, error) {
	all := &api.SkillListResponse{Items: []api.Skill{}}
	params := &api.ListSkillsParams{}
	if opts != nil && opts.ProjectID != "" {
		params.ProjectId = &opts.ProjectID
	}
	for {
		resp, err := c.ac.ListSkillsWithResponse(ctx, params)
		if err != nil {
			return nil, fmt.Errorf("mobius: list skills: %w", err)
		}
		if resp.JSON200 == nil {
			return nil, unexpectedResourceStatus("list skills", resp.HTTPResponse, resp.Body)
		}
		all.Items = append(all.Items, resp.JSON200.Items...)
		next := resp.JSON200.NextCursor
		if next == nil || *next == "" {
			return all, nil
		}
		cursor := api.CursorParam(*next)
		params.Cursor = &cursor
	}
}

// CreateSkill creates an org-owned skill.
func (c *Client) CreateSkill(ctx context.Context, req api.SkillRequest) (*api.Skill, error) {
	resp, err := c.ac.CreateSkillWithResponse(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("mobius: create skill: %w", err)
	}
	if resp.JSON201 == nil {
		return nil, unexpectedResourceStatus("create skill", resp.HTTPResponse, resp.Body)
	}
	return resp.JSON201, nil
}

// ImportSkillOptions adjusts [Client.ImportSkill].
type ImportSkillOptions struct {
	// Name overrides the name the document declares.
	Name string
	// Files are the skill's supporting text files, keyed by path relative to
	// SKILL.md: references/, assets/, examples/, tests/ or scripts/, or a
	// root LICENSE file.
	Files map[string]string
}

// ImportSkill imports a Claude Code or Dive-style skill document into an
// org-owned skill. The content string is sent verbatim, including any
// YAML frontmatter. opts may be nil.
func (c *Client) ImportSkill(ctx context.Context, content string, opts *ImportSkillOptions) (*api.Skill, error) {
	req := api.ImportSkillRequest{Content: content}
	if opts != nil {
		if opts.Name != "" {
			req.Name = &opts.Name
		}
		if len(opts.Files) > 0 {
			files := opts.Files
			req.Files = &files
		}
	}
	resp, err := c.ac.ImportSkillWithResponse(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("mobius: import skill: %w", err)
	}
	if resp.JSON201 == nil {
		return nil, unexpectedResourceStatus("import skill", resp.HTTPResponse, resp.Body)
	}
	return resp.JSON201, nil
}

// GetSkill returns a single org-owned, organization-shared, or system
// skill by ID.
func (c *Client) GetSkill(ctx context.Context, skillID string) (*api.Skill, error) {
	resp, err := c.ac.GetSkillWithResponse(ctx, skillID)
	if err != nil {
		return nil, fmt.Errorf("mobius: get skill: %w", err)
	}
	if resp.JSON200 == nil {
		return nil, unexpectedResourceStatus("get skill", resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200, nil
}

// UpdateSkill changes the fields set in req and leaves the others as they
// are. ProjectId moves the skill into a project, or out of its project when
// empty; the server refuses it together with any other field.
func (c *Client) UpdateSkill(ctx context.Context, skillID string, req api.UpdateSkillRequest) (*api.Skill, error) {
	resp, err := c.ac.UpdateSkillWithResponse(ctx, skillID, req)
	if err != nil {
		return nil, fmt.Errorf("mobius: update skill: %w", err)
	}
	if resp.JSON200 == nil {
		return nil, unexpectedResourceStatus("update skill", resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200, nil
}

// DeleteSkill deletes an org-owned skill. The skill is automatically
// detached from any agents that reference it.
func (c *Client) DeleteSkill(ctx context.Context, skillID string) error {
	resp, err := c.ac.DeleteSkillWithResponse(ctx, skillID)
	if err != nil {
		return fmt.Errorf("mobius: delete skill: %w", err)
	}
	if resp.StatusCode() != http.StatusNoContent {
		return unexpectedResourceStatus("delete skill", resp.HTTPResponse, resp.Body)
	}
	return nil
}

// ListAgentSkillAssignments lists every skill assigned to an agent in
// assignment order, following pages until the server reports none left.
func (c *Client) ListAgentSkillAssignments(ctx context.Context, agentID string) (*api.SkillAssignmentListResponse, error) {
	all := &api.SkillAssignmentListResponse{Items: []api.SkillAssignment{}}
	params := &api.ListAgentSkillAssignmentsParams{}
	for {
		resp, err := c.ac.ListAgentSkillAssignmentsWithResponse(ctx, api.AgentPathParam(agentID), params)
		if err != nil {
			return nil, fmt.Errorf("mobius: list agent skill assignments: %w", err)
		}
		if resp.JSON200 == nil {
			return nil, unexpectedResourceStatus("list agent skill assignments", resp.HTTPResponse, resp.Body)
		}
		all.Items = append(all.Items, resp.JSON200.Items...)
		next := resp.JSON200.NextCursor
		if next == nil || *next == "" {
			return all, nil
		}
		params.Cursor = next
	}
}

// ReplaceAgentSkillAssignments replaces the agent's skill assignment set as
// a whole with skillIDs, in the given order. Pass an empty slice to remove
// every assignment.
func (c *Client) ReplaceAgentSkillAssignments(ctx context.Context, agentID string, skillIDs []string) (*api.SkillAssignmentListResponse, error) {
	if skillIDs == nil {
		skillIDs = []string{}
	}
	req := api.ReplaceSkillsRequest{SkillIds: skillIDs}
	resp, err := c.ac.ReplaceAgentSkillAssignmentsWithResponse(ctx, api.AgentPathParam(agentID), req)
	if err != nil {
		return nil, fmt.Errorf("mobius: replace agent skill assignments: %w", err)
	}
	if resp.JSON200 == nil {
		return nil, unexpectedResourceStatus("replace agent skill assignments", resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200, nil
}
