package mcp

import (
	"strings"
	"testing"
)

func TestTaskAgentsToolDescribesMachineCapabilities(t *testing.T) {
	var description string
	for _, tool := range taskRoutingMCPTools {
		if tool.Name == "task_agents" {
			description = tool.Description
		}
	}
	tests := []struct {
		name string
		want string
	}{
		{name: "busy machines are listed", want: "busy machines included"},
		{name: "machine id", want: "machine_id"},
		{name: "hostname", want: "hostname"},
		{name: "operating system", want: "os"},
		{name: "providers", want: "providers"},
		{name: "rank", want: "rank"},
		{name: "limit", want: "max_task_agents"},
		{name: "running", want: "running_task_agents"},
		{name: "free capacity", want: "free_task_agents"},
		{name: "checkout", want: "has_checkout"},
		{name: "purpose", want: "OS-specific work"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if !strings.Contains(description, tt.want) {
				t.Errorf("task_agents description\n Recv: %#v\n Want it to mention %#v", description, tt.want)
			}
		})
	}
}
