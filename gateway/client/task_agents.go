package client

import (
	"context"
	"fmt"
	"sort"

	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
)

// TaskAgentMachine describes one machine that runs task agents for a project,
// whether or not it has free capacity. Rank, limit and running count cover
// the whole machine, across its projects and providers.
type TaskAgentMachine struct {
	MachineID         string   `json:"machine_id"`
	Hostname          *string  `json:"hostname,omitempty"`
	OS                string   `json:"os"`
	Providers         []string `json:"providers"`
	Rank              int      `json:"rank"`
	MaxTaskAgents     int      `json:"max_task_agents"`
	RunningTaskAgents int      `json:"running_task_agents"`
	FreeTaskAgents    int      `json:"free_task_agents"`
	HasCheckout       bool     `json:"has_checkout"`
}

// TaskAgents returns every machine that runs task agents for a checkout whose
// canonical remote matches the gateway project, busy machines included.
// Discovery is read-only and makes one project lookup and one
// target-directory lookup.
func (c *Client) TaskAgents(ctx context.Context, project, checkoutRemote, requiredOS string) ([]TaskAgentMachine, error) {
	if requiredOS != "" && requiredOS != "linux" && requiredOS != "windows" && requiredOS != "macos" {
		return nil, fmt.Errorf("unsupported OS %q: use linux, windows or macos", requiredOS)
	}
	directory, err := c.checkoutTaskTargetDirectory(ctx, project, checkoutRemote)
	if err != nil {
		return nil, err
	}
	return taskAgentMachines(directory, requiredOS), nil
}

// taskAgentMachines groups the directory's machine and provider entries by
// machine, in rank order.
func taskAgentMachines(directory storage.TargetDirectory, requiredOS string) []TaskAgentMachine {
	machines := []TaskAgentMachine{}
	index := make(map[string]int)
	for _, entry := range directory.Machines {
		if !entry.Target.Valid() || (requiredOS != "" && entry.OS != requiredOS) {
			continue
		}
		i, ok := index[entry.Target.MachineID]
		if !ok {
			i = len(machines)
			index[entry.Target.MachineID] = i
			machines = append(machines, TaskAgentMachine{
				MachineID: entry.Target.MachineID, Hostname: entry.Hostname, OS: entry.OS, Providers: []string{},
				Rank: entry.Rank, MaxTaskAgents: entry.MaxTaskAgents, RunningTaskAgents: entry.RunningTaskAgents,
				FreeTaskAgents: entry.FreeSlots, HasCheckout: entry.HasCheckout,
			})
		}
		machines[i].Providers = append(machines[i].Providers, entry.Target.Provider)
	}
	for i := range machines {
		sort.Strings(machines[i].Providers)
	}
	sort.SliceStable(machines, func(i, j int) bool { return machines[i].Rank < machines[j].Rank })
	return machines
}

func (c *Client) checkoutTaskTargetDirectory(ctx context.Context, project, checkoutRemote string) (storage.TargetDirectory, error) {
	remote, err := projectid.CanonicalRemote(checkoutRemote)
	if err != nil {
		return storage.TargetDirectory{}, fmt.Errorf("current checkout has no canonical repository binding")
	}
	project = projectid.NormalizeIdent(project)
	listed, err := c.Projects(ctx)
	if err != nil {
		return storage.TargetDirectory{}, err
	}
	var binding *string
	for i := range listed {
		if listed[i].Ident == project {
			binding = listed[i].CanonicalRemote
			break
		}
	}
	var canonical string
	if binding != nil {
		canonical, _ = projectid.CanonicalRemote(*binding)
	}
	if canonical != remote {
		return storage.TargetDirectory{}, fmt.Errorf("current checkout is not bound to gateway project %q", project)
	}
	directory, err := c.TaskTargetDirectory(ctx, project)
	if err != nil {
		return storage.TargetDirectory{}, err
	}
	canonical = ""
	if directory.CanonicalRemote != nil {
		canonical, _ = projectid.CanonicalRemote(*directory.CanonicalRemote)
	}
	if canonical != remote {
		return storage.TargetDirectory{}, fmt.Errorf("task target directory does not match the current checkout repository")
	}
	return directory, nil
}

func (c *Client) TaskMachineTargets(ctx context.Context, project string) ([]storage.TaskMachineCapacity, error) {
	directory, err := c.TaskTargetDirectory(ctx, project)
	if err != nil {
		return nil, err
	}
	return machineTaskTargets(directory, ""), nil
}

func machineTaskTargets(directory storage.TargetDirectory, requiredOS string) []storage.TaskMachineCapacity {
	selected := []storage.TaskMachineCapacity{}
	for _, entry := range directory.Machines {
		if entry.Target.Valid() && entry.FreeSlots > 0 && (requiredOS == "" || entry.OS == requiredOS) {
			selected = append(selected, entry)
		}
	}
	return selected
}
