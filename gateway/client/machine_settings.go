package client

import (
	"context"
	"fmt"
	"net/url"

	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/identity/agent"
)

type machineSettingsWire struct {
	Machines       []storage.MachineSetting `json:"machines"`
	KnownHostnames []string                 `json:"known_hostnames,omitempty"`
}

// MachineSettings reads the fleet's machine list in rank order and the
// hostnames the server has seen.
func (c *Client) MachineSettings(ctx context.Context) ([]storage.MachineSetting, []string, error) {
	var response machineSettingsWire
	if err := c.do(ctx, "GET", "/v1/machines", nil, nil, &response); err != nil {
		return nil, nil, err
	}
	return response.Machines, response.KnownHostnames, nil
}

// SetMachineSettings replaces the machine list and returns the saved list.
func (c *Client) SetMachineSettings(ctx context.Context, machines []storage.MachineSetting) ([]storage.MachineSetting, error) {
	if machines == nil {
		machines = []storage.MachineSetting{}
	}
	var response machineSettingsWire
	if err := c.do(ctx, "PUT", "/v1/machines", machineSettingsWire{Machines: machines}, nil, &response); err != nil {
		return nil, err
	}
	return response.Machines, nil
}

// ReduceTaskAgentLimit lowers this machine's task agent limit to the number
// of task agents it runs now, at least one. The server keeps the current
// limit when it is already that low.
func (c *Client) ReduceTaskAgentLimit(ctx context.Context, running int) error {
	_, hostname := agent.MachineMetadata()
	if hostname == nil {
		return fmt.Errorf("this machine has no usable hostname")
	}
	if running < 1 {
		running = 1
	}
	input := struct {
		MaxTaskAgents int `json:"max_task_agents"`
	}{running}
	return c.do(ctx, "PUT", "/v1/machines/"+url.PathEscape(*hostname)+"/task-agent-limit", input, nil, nil)
}
