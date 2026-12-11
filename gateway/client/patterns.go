package client

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/nitecon/amux/identity/agent"
	"github.com/nitecon/amux/storage"
)

type PatternCreate struct {
	Title        string   `json:"title"`
	Slug         *string  `json:"slug,omitempty"`
	Summary      *string  `json:"summary,omitempty"`
	Body         string   `json:"body"`
	Labels       []string `json:"labels,omitempty"`
	Version      string   `json:"version"`
	State        string   `json:"state"`
	SupersededBy *string  `json:"superseded_by,omitempty"`
}
type PatternUpdate struct {
	Title        *string  `json:"title,omitempty"`
	Slug         *string  `json:"slug,omitempty"`
	Summary      *string  `json:"summary,omitempty"`
	Body         *string  `json:"body,omitempty"`
	Labels       []string `json:"labels,omitempty"`
	Version      *string  `json:"version,omitempty"`
	State        *string  `json:"state,omitempty"`
	SupersededBy *string  `json:"superseded_by,omitempty"`
}

func patternRequestPath(id string) (string, error) {
	if strings.TrimSpace(id) == "" {
		return "", fmt.Errorf("pattern identifier is required")
	}
	return "/v1/patterns/" + url.PathEscape(id), nil
}
func (c *Client) patternRequest(ctx context.Context, method, path string, body any, origin agent.Origin, out any) error {
	return c.patternRequestOptional(ctx, method, path, body, &origin, out)
}
func (c *Client) patternRequestOptional(ctx context.Context, method, path string, body any, origin *agent.Origin, out any) error {
	actor, err := agent.NormalizeOrigin(origin)
	if err != nil {
		return err
	}
	headers := http.Header{}
	if actor != nil {
		headers.Set("X-Agent-Id", actor.SessionID)
	}
	return c.doTaskGoalLimitWithHeaders(ctx, method, path, body, actor, nil, out, 5<<20, headers)
}
func (c *Client) ListPatterns(ctx context.Context, origin agent.Origin, f storage.PatternFilters) ([]storage.PatternSummary, error) {
	q := url.Values{}
	for k, v := range map[string]*string{"q": f.Query, "label": f.Label, "version": f.Version, "state": f.State, "superseded_by": f.SupersededBy} {
		if v != nil && strings.TrimSpace(*v) != "" {
			q.Set(k, *v)
		}
	}
	path := "/v1/patterns"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var out []storage.PatternSummary
	if err := c.patternRequest(ctx, http.MethodGet, path, nil, origin, &out); err != nil {
		return nil, err
	}
	if out == nil {
		return nil, fmt.Errorf("invalid pattern list response")
	}
	for _, p := range out {
		if p.ID == "" || p.Slug == "" {
			return nil, fmt.Errorf("invalid pattern list response")
		}
	}
	return out, nil
}
func (c *Client) GetPattern(ctx context.Context, origin agent.Origin, id string) (*storage.Pattern, error) {
	return c.getPattern(ctx, &origin, id)
}

// GetStandalonePattern reads a pattern without asserting an agent session.
func (c *Client) GetStandalonePattern(ctx context.Context, id string) (*storage.Pattern, error) {
	return c.getPattern(ctx, nil, id)
}
func (c *Client) getPattern(ctx context.Context, origin *agent.Origin, id string) (*storage.Pattern, error) {
	path, err := patternRequestPath(id)
	if err != nil {
		return nil, err
	}
	var out storage.Pattern
	if err = c.patternRequestOptional(ctx, http.MethodGet, path, nil, origin, &out); err != nil {
		return nil, err
	}
	if out.ID == "" || out.Slug == "" || (id != out.ID && id != out.Slug) {
		return nil, fmt.Errorf("invalid pattern response")
	}
	return &out, nil
}
func (c *Client) CreatePattern(ctx context.Context, origin agent.Origin, input PatternCreate) (*storage.Pattern, error) {
	return c.CreatePreparedPattern(ctx, origin, input, nil)
}

// CreatePreparedPattern retains the author metadata of a local pattern file.
// The request origin remains the bound native session.
func (c *Client) CreatePreparedPattern(ctx context.Context, origin agent.Origin, input PatternCreate, author *string) (*storage.Pattern, error) {
	return c.createPreparedPattern(ctx, &origin, input, author)
}

// CreateStandalonePattern publishes a prepared pattern without agent headers.
func (c *Client) CreateStandalonePattern(ctx context.Context, input PatternCreate, author *string) (*storage.Pattern, error) {
	return c.createPreparedPattern(ctx, nil, input, author)
}
func (c *Client) createPreparedPattern(ctx context.Context, origin *agent.Origin, input PatternCreate, author *string) (*storage.Pattern, error) {
	actor, err := agent.NormalizeOrigin(origin)
	if err != nil {
		return nil, err
	}
	var out storage.Pattern
	wire := struct {
		PatternCreate
		Author *string `json:"author,omitempty"`
	}{input, author}
	err = c.patternRequestOptional(ctx, http.MethodPost, "/v1/patterns", wire, actor, &out)
	if err != nil {
		var response *HTTPError
		if errors.As(err, &response) && response.Status == http.StatusConflict {
			return nil, fmt.Errorf("pattern slug already exists; use an explicit slug to update the existing pattern: %w", err)
		}
		return nil, fmt.Errorf("pattern creation not confirmed; inspect patterns before retrying: %w", err)
	}
	expectedAuthor := "user"
	if actor != nil {
		expectedAuthor = actor.SessionID
	}
	if author != nil && strings.TrimSpace(*author) != "" {
		expectedAuthor = strings.TrimSpace(*author)
	}
	if out.ID == "" || out.Slug == "" || out.Author != expectedAuthor {
		return nil, fmt.Errorf("pattern creation uncertain; inspect patterns before retrying")
	}
	return &out, nil
}
func (c *Client) UpdatePattern(ctx context.Context, origin agent.Origin, id string, input PatternUpdate) (*storage.Pattern, error) {
	return c.updatePattern(ctx, &origin, id, input)
}

// UpdateStandalonePattern updates a pattern without asserting an agent session.
func (c *Client) UpdateStandalonePattern(ctx context.Context, id string, input PatternUpdate) (*storage.Pattern, error) {
	return c.updatePattern(ctx, nil, id, input)
}
func (c *Client) updatePattern(ctx context.Context, origin *agent.Origin, id string, input PatternUpdate) (*storage.Pattern, error) {
	current, err := c.getPattern(ctx, origin, id)
	if err != nil {
		return nil, err
	}
	path, _ := patternRequestPath(current.ID)
	var out storage.Pattern
	err = c.patternRequestOptional(ctx, http.MethodPatch, path, input, origin, &out)
	if err != nil {
		return nil, fmt.Errorf("pattern update not confirmed; inspect pattern before retrying: %w", err)
	}
	if out.ID != current.ID || out.Slug == "" {
		return nil, fmt.Errorf("pattern update uncertain; inspect pattern before retrying")
	}
	return &out, nil
}
func (c *Client) DeletePattern(ctx context.Context, origin agent.Origin, id string) (bool, error) {
	current, err := c.GetPattern(ctx, origin, id)
	if err != nil {
		return false, err
	}
	path, _ := patternRequestPath(current.ID)
	var out struct {
		Deleted *bool `json:"deleted"`
	}
	if err = c.patternRequest(ctx, http.MethodDelete, path, nil, origin, &out); err != nil {
		return false, fmt.Errorf("pattern deletion not confirmed; inspect patterns before retrying: %w", err)
	}
	if out.Deleted == nil || !*out.Deleted {
		return false, fmt.Errorf("pattern deletion uncertain; inspect patterns before retrying")
	}
	return true, nil
}
func (c *Client) PatternComments(ctx context.Context, origin agent.Origin, id string) ([]storage.PatternComment, error) {
	current, err := c.GetPattern(ctx, origin, id)
	if err != nil {
		return nil, err
	}
	path, _ := patternRequestPath(current.ID)
	var out []storage.PatternComment
	if err = c.patternRequest(ctx, http.MethodGet, path+"/comments", nil, origin, &out); err != nil {
		return nil, err
	}
	if out == nil {
		return nil, fmt.Errorf("invalid pattern comments response")
	}
	for _, item := range out {
		if item.ID == "" || item.PatternID != current.ID {
			return nil, fmt.Errorf("invalid pattern comments response")
		}
	}
	return out, nil
}
func (c *Client) CommentPattern(ctx context.Context, origin agent.Origin, id, content string) (*storage.PatternComment, error) {
	current, err := c.GetPattern(ctx, origin, id)
	if err != nil {
		return nil, err
	}
	path, _ := patternRequestPath(current.ID)
	var out storage.PatternComment
	input := struct {
		Content string `json:"content"`
	}{content}
	if err = c.patternRequest(ctx, http.MethodPost, path+"/comments", input, origin, &out); err != nil {
		return nil, fmt.Errorf("pattern comment not confirmed; inspect comments before retrying: %w", err)
	}
	actor, err := agent.NormalizeOrigin(&origin)
	if err != nil {
		return nil, err
	}
	if out.ID == "" || out.PatternID != current.ID || out.Author != actor.SessionID || out.AuthorType != "agent" {
		return nil, fmt.Errorf("pattern comment uncertain; inspect comments before retrying")
	}
	return &out, nil
}
