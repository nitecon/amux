package client

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tasks/schedule"
)

// taskScheduleError names the cause of the statuses the schedule routes
// return, since transport errors carry no response text.
func taskScheduleError(err error) error {
	var response *HTTPError
	if !errors.As(err, &response) {
		return err
	}
	switch response.Status {
	case http.StatusNotFound:
		return fmt.Errorf("project or task schedule not found; the gateway may also predate task schedules: %w", err)
	case http.StatusConflict:
		return fmt.Errorf("a task schedule with this name already exists in the project: %w", err)
	}
	return err
}

func taskSchedulePath(project string, name ...string) string {
	path := "/v1/projects/" + url.PathEscape(project) + "/schedules"
	for _, part := range name {
		path += "/" + url.PathEscape(part)
	}
	return path
}

func (c *Client) TaskSchedules(ctx context.Context, project string) ([]storage.TaskSchedule, error) {
	var schedules []storage.TaskSchedule
	err := c.do(ctx, http.MethodGet, taskSchedulePath(project), nil, nil, &schedules)
	return schedules, taskScheduleError(err)
}

func (c *Client) CreateTaskSchedule(ctx context.Context, project string, input storage.TaskScheduleInput) (*storage.TaskSchedule, error) {
	input, err := schedule.NormalizeInput(input)
	if err != nil {
		return nil, err
	}
	var schedule storage.TaskSchedule
	if err := c.do(ctx, http.MethodPost, taskSchedulePath(project), input, nil, &schedule); err != nil {
		return nil, taskScheduleError(err)
	}
	return &schedule, nil
}

func (c *Client) SetTaskScheduleEnabled(ctx context.Context, project, name string, enabled bool) (*storage.TaskSchedule, error) {
	return c.UpdateTaskSchedule(ctx, project, name, storage.TaskScheduleUpdate{Enabled: &enabled})
}

// UpdateTaskSchedule changes the supplied fields of a schedule in place.
func (c *Client) UpdateTaskSchedule(ctx context.Context, project, name string, update storage.TaskScheduleUpdate) (*storage.TaskSchedule, error) {
	var schedule storage.TaskSchedule
	if err := c.do(ctx, http.MethodPatch, taskSchedulePath(project, name), update, nil, &schedule); err != nil {
		return nil, taskScheduleError(err)
	}
	return &schedule, nil
}

func (c *Client) DeleteTaskSchedule(ctx context.Context, project, name string) error {
	return taskScheduleError(c.do(ctx, http.MethodDelete, taskSchedulePath(project, name), nil, nil, nil))
}

func (c *Client) TaskScheduleRuns(ctx context.Context, project, name string, limit int) ([]storage.TaskScheduleRun, error) {
	var runs []storage.TaskScheduleRun
	err := c.do(ctx, http.MethodGet, taskSchedulePath(project, name, "runs")+"?limit="+strconv.Itoa(limit), nil, nil, &runs)
	return runs, taskScheduleError(err)
}
