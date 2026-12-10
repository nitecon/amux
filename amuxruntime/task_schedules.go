package amuxruntime

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"

	"github.com/nitecon/amux/config"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
)

func taskScheduleClient() (*gatewayclient.Client, error) {
	settings := config.Get()
	client, _, err := gatewayclient.NewForProfile(settings.GatewayEndpoint, settings.EnrolledProfile, os.Getenv(settings.APIKeyEnv))
	return client, err
}

// taskScheduleError names the cause of the statuses the schedule routes
// return, since transport errors carry no response text.
func taskScheduleError(err error) error {
	var response *gatewayclient.HTTPError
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

func TaskSchedules(ctx context.Context, project string) ([]storage.TaskSchedule, error) {
	client, err := taskScheduleClient()
	if err != nil {
		return nil, err
	}
	schedules, err := client.TaskSchedules(ctx, project)
	return schedules, taskScheduleError(err)
}

// CreateTaskSchedule validates the definition locally so a rejected cron
// expression or timezone is explained before the gateway is contacted.
func CreateTaskSchedule(ctx context.Context, project string, input storage.TaskScheduleInput) (*storage.TaskSchedule, error) {
	input, err := storage.NormalizeTaskScheduleInput(input)
	if err != nil {
		return nil, err
	}
	client, err := taskScheduleClient()
	if err != nil {
		return nil, err
	}
	schedule, err := client.CreateTaskSchedule(ctx, project, input)
	return schedule, taskScheduleError(err)
}

func SetTaskScheduleEnabled(ctx context.Context, project, name string, enabled bool) (*storage.TaskSchedule, error) {
	client, err := taskScheduleClient()
	if err != nil {
		return nil, err
	}
	schedule, err := client.SetTaskScheduleEnabled(ctx, project, name, enabled)
	return schedule, taskScheduleError(err)
}

func DeleteTaskSchedule(ctx context.Context, project, name string) error {
	client, err := taskScheduleClient()
	if err != nil {
		return err
	}
	return taskScheduleError(client.DeleteTaskSchedule(ctx, project, name))
}

func TaskScheduleRuns(ctx context.Context, project, name string, limit int) ([]storage.TaskScheduleRun, error) {
	client, err := taskScheduleClient()
	if err != nil {
		return nil, err
	}
	runs, err := client.TaskScheduleRuns(ctx, project, name, limit)
	return runs, taskScheduleError(err)
}
