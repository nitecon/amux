package client

import (
	"context"
	"errors"
	"net/http"

	"github.com/nitecon/amux/update"
)

// AutoUpdate reads the fleet's auto-update switch. A gateway from before the
// feature has no switch, which reads as off.
func (c *Client) AutoUpdate(ctx context.Context) (bool, error) {
	var overview struct {
		AutoUpdate bool `json:"auto_update"`
	}
	err := c.do(ctx, "GET", "/v1/updates", nil, nil, &overview)
	var response *HTTPError
	if errors.As(err, &response) && response.Status == http.StatusNotFound {
		return false, nil
	}
	return overview.AutoUpdate, err
}

// Updates reads the fleet's auto-update switch and the reports the gateway holds.
func (c *Client) Updates(ctx context.Context) (*update.Overview, error) {
	var overview update.Overview
	if err := c.do(ctx, "GET", "/v1/updates", nil, nil, &overview); err != nil {
		return nil, err
	}
	return &overview, nil
}

// ReportUpdate records one auto-update report on the gateway.
func (c *Client) ReportUpdate(ctx context.Context, report update.Report) error {
	return c.do(ctx, "POST", "/v1/updates", report, nil, nil)
}
