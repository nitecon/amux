package client

import (
	"context"
	"errors"

	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/identity/agent"
)

// OwnedActiveTask checks the current task snapshot before a client launches
// a provider. An assignment event alone cannot authorize execution.
func (c *Client) OwnedActiveTask(ctx context.Context, project, id string, owner agent.Origin) (*storage.Task, error) {
	detail, err := c.TaskDetail(ctx, project, id)
	if err != nil {
		var response *HTTPError
		if errors.As(err, &response) && response.Status == 404 {
			return nil, nil
		}
		return nil, err
	}
	task := &detail.Task
	if task.ID != id || task.OwnerOrigin == nil || *task.OwnerOrigin != owner {
		return nil, nil
	}
	if task.Status != "todo" && !storage.IsActiveTaskStatus(task.Status) {
		return nil, nil
	}
	return task, nil
}
