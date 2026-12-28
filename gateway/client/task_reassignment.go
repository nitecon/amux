package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"

	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
)

// AssignTask reserves a task for a machine and provider.
func (c *Client) AssignTask(ctx context.Context, project, id string, target storage.TaskMachineTarget) (*storage.Task, error) {
	project = projectid.NormalizeIdent(project)
	if !canonicalDelegationID(id) || !target.Valid() {
		return nil, fmt.Errorf("assignment requires a canonical task ID, machine and provider")
	}
	var result json.RawMessage
	path := taskPath(project) + "/" + url.PathEscape(id) + "/assign"
	if err := c.do(ctx, http.MethodPost, path, struct {
		Target storage.TaskMachineTarget `json:"target"`
	}{target}, nil, &result); err != nil {
		return nil, fmt.Errorf("assignment not confirmed; inspect the task before retrying: %w", err)
	}
	ack, err := taskAcknowledgement(result, project, id)
	if err != nil || !TaskAssignedTo(ack, target) {
		return nil, fmt.Errorf("assignment receipt did not confirm the requested machine and provider; inspect the task before retrying")
	}
	return ack, nil
}

func TaskAssignedTo(task *storage.Task, target storage.TaskMachineTarget) bool {
	var routing storage.TaskRouting
	return task != nil && (task.Status == "todo" || storage.IsActiveTaskStatus(task.Status)) &&
		json.Unmarshal(task.Routing, &routing) == nil && routing.Mode == "machine" &&
		routing.Target != nil && *routing.Target == target
}
