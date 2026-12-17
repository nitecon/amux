package client

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/identity/agent"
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
	var response *HTTPError
	if errors.As(err, &response) {
		switch response.Status {
		case http.StatusFailedDependency:
			err = checkoutBindingError(storage.ErrTaskCheckoutPrerequisite, response.checkoutDetail)
		case http.StatusUnprocessableEntity:
			err = checkoutBindingError(storage.ErrTaskCheckoutEvidence, response.checkoutDetail)
		}
	}
	return result, err
}

func checkoutBindingError(cause error, detail string) error {
	if message, ok := strings.CutPrefix(detail, cause.Error()+": "); ok {
		return fmt.Errorf("%w: %s", cause, message)
	}
	return cause
}
