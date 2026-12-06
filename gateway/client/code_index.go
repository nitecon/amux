package client

import (
	"context"
	"net/http"
	"net/url"

	"github.com/nitecon/amux/storage"
)

func codeIndexPath(project, checkout string) string {
	return "/v1/projects/" + url.PathEscape(project) + "/tools/indexes/" + url.PathEscape(checkout)
}

func (c *Client) CodeIndex(ctx context.Context, project, checkout string) (*storage.CodeIndex, error) {
	var result *storage.CodeIndex
	// Match the index upload bound, plus the JSON encoder's trailing newline.
	err := c.doTaskGoalLimit(ctx, http.MethodGet, codeIndexPath(project, checkout), nil, nil, nil, &result, (64<<20)+1)
	return result, err
}

func (c *Client) SaveCodeIndex(ctx context.Context, index storage.CodeIndex) error {
	return c.do(ctx, http.MethodPut, codeIndexPath(index.ProjectIdent, index.CheckoutID), index, nil, nil)
}

func (c *Client) DeleteCodeIndex(ctx context.Context, project, checkout string) error {
	return c.do(ctx, http.MethodDelete, codeIndexPath(project, checkout), nil, nil, nil)
}
