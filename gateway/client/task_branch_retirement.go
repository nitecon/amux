package client

import (
	"context"
	"net/http"
	"net/url"

	"github.com/nitecon/amux/storage"
)

func (c *Client) PendingTaskBranchRetirements(ctx context.Context, project string) ([]storage.TaskBranchRetirement, error) {
	var result []storage.TaskBranchRetirement
	err := c.do(ctx, http.MethodGet, "/v1/projects/"+url.PathEscape(project)+"/task-branch-retirements", nil, nil, &result)
	return result, err
}

func (c *Client) BeginTaskBranchRetirement(ctx context.Context, project, id, branch, expectedCommit string) (*storage.TaskBranchRetirement, error) {
	request := struct {
		Branch         string `json:"branch"`
		ExpectedCommit string `json:"expected_commit"`
	}{branch, expectedCommit}
	var result *storage.TaskBranchRetirement
	err := c.do(ctx, http.MethodPut, taskPath(project)+"/"+url.PathEscape(id)+"/branch-retirement", request, nil, &result)
	return result, err
}

func (c *Client) FinishTaskBranchRetirement(ctx context.Context, project, id, branch, expectedCommit string, deleted bool) error {
	request := struct {
		Branch         string `json:"branch"`
		ExpectedCommit string `json:"expected_commit"`
		Deleted        bool   `json:"deleted"`
	}{branch, expectedCommit, deleted}
	return c.do(ctx, http.MethodPut, taskPath(project)+"/"+url.PathEscape(id)+"/branch-retirement", request, nil, nil)
}
