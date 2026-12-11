package client

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

	"github.com/nitecon/amux/storage"
)

func taskSchedulePath(project string, name ...string) string {
	path := "/v1/projects/" + url.PathEscape(project) + "/schedules"
	for _, part := range name {
		path += "/" + url.PathEscape(part)
	}
	return path
}

func (c *Client) TaskSchedules(ctx context.Context, project string) ([]storage.TaskSchedule, error) {
	var schedules []storage.TaskSchedule
	return schedules, c.do(ctx, http.MethodGet, taskSchedulePath(project), nil, nil, &schedules)
}

func (c *Client) CreateTaskSchedule(ctx context.Context, project string, input storage.TaskScheduleInput) (*storage.TaskSchedule, error) {
	var schedule storage.TaskSchedule
	if err := c.do(ctx, http.MethodPost, taskSchedulePath(project), input, nil, &schedule); err != nil {
		return nil, err
	}
	return &schedule, nil
}

func (c *Client) SetTaskScheduleEnabled(ctx context.Context, project, name string, enabled bool) (*storage.TaskSchedule, error) {
	var schedule storage.TaskSchedule
	if err := c.do(ctx, http.MethodPatch, taskSchedulePath(project, name), map[string]bool{"enabled": enabled}, nil, &schedule); err != nil {
		return nil, err
	}
	return &schedule, nil
}

func (c *Client) DeleteTaskSchedule(ctx context.Context, project, name string) error {
	return c.do(ctx, http.MethodDelete, taskSchedulePath(project, name), nil, nil, nil)
}

func (c *Client) TaskScheduleRuns(ctx context.Context, project, name string, limit int) ([]storage.TaskScheduleRun, error) {
	var runs []storage.TaskScheduleRun
	return runs, c.do(ctx, http.MethodGet, taskSchedulePath(project, name, "runs")+"?limit="+strconv.Itoa(limit), nil, nil, &runs)
}
