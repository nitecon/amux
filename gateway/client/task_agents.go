package client

import (
	"context"
	"fmt"

	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
)

// TaskAgents returns the live targets for a checkout whose canonical remote
// matches the gateway project. Discovery is read-only and makes one project
// lookup and one target-directory lookup.
func (c *Client) TaskAgents(ctx context.Context, project, checkoutRemote, requiredOS string) ([]storage.TaskMachineCapacity, error) {
	if requiredOS != "" && requiredOS != "linux" && requiredOS != "windows" && requiredOS != "macos" {
		return nil, fmt.Errorf("unsupported OS %q: use linux, windows or macos", requiredOS)
	}
	directory, err := c.checkoutTaskTargetDirectory(ctx, project, checkoutRemote)
	if err != nil {
		return nil, err
	}
	return machineTaskTargets(directory, requiredOS), nil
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
