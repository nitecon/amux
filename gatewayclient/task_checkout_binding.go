package gatewayclient

import (
	"context"
	"net/http"
	"net/url"

	"github.com/nitecon/amux/identity/agent"
	"github.com/nitecon/amux/storage"
)

func checkoutBindingPath(project, id string) string {
	return taskPath(project) + "/" + url.PathEscape(id) + "/checkout-binding"
}

func (c *Client) ObserveLargeRepository(ctx context.Context, project, repository string, actor agent.Origin) error {
	request := struct {
		Repository string `json:"repository"`
	}{repository}
	return c.do(ctx, http.MethodPut, "/v1/projects/"+url.PathEscape(project)+"/large-repository", request, &actor, nil)
}
func (c *Client) TaskCheckoutBinding(ctx context.Context, project, id string) (*storage.TaskCheckoutBinding, error) {
	var result *storage.TaskCheckoutBinding
	err := c.do(ctx, http.MethodGet, checkoutBindingPath(project, id), nil, nil, &result)
	return result, err
}
func (c *Client) BindTaskCheckout(ctx context.Context, project, id string, b storage.TaskCheckoutBinding, actor agent.Origin) (*storage.TaskCheckoutBinding, error) {
	var result *storage.TaskCheckoutBinding
	err := c.do(ctx, http.MethodPut, checkoutBindingPath(project, id), b, &actor, &result)
	return result, err
}
