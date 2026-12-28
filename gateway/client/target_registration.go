package client

import (
	"context"
	"fmt"
	"net/http"
	"net/url"

	"github.com/google/uuid"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/identity/agent"
)

type targetRegistrationBody struct {
	Slot            *int    `json:"slot,omitempty"`
	Chat            bool    `json:"chat,omitempty"`
	Generation      string  `json:"generation"`
	CanonicalRemote *string `json:"canonical_remote"`
	DisplayName     *string `json:"display_name"`
	Hostname        *string `json:"hostname"`
}

func taskTargetsPath(project string) string {
	return "/v1/projects/" + url.PathEscape(project) + "/task-targets"
}

// RegisterTarget explicitly advertises the caller's native target for manual
// routing. The origin is sent only in the standard native-origin headers.
func (c *Client) RegisterTarget(ctx context.Context, project string, request storage.TargetRegistration) (storage.RegisteredTarget, error) {
	origin, err := agent.NormalizeOrigin(&request.Origin)
	if err != nil || origin == nil {
		return storage.RegisteredTarget{}, fmt.Errorf("target registration requires a complete native agent origin")
	}
	body := targetRegistrationBody{
		Generation: request.Generation, CanonicalRemote: request.CanonicalRemote,
		DisplayName: request.DisplayName, Hostname: request.Hostname,
		Slot: request.Slot, Chat: request.Chat,
	}
	var registered storage.RegisteredTarget
	if err := c.do(ctx, http.MethodPost, taskTargetsPath(project), body, origin, &registered); err != nil {
		return storage.RegisteredTarget{}, err
	}
	if registered.Target.Generation == "" || registered.Target.Origin != *origin || registered.SeenAt <= 0 || registered.ExpiresAt <= registered.SeenAt {
		return storage.RegisteredTarget{}, fmt.Errorf("invalid gateway target registration response")
	}
	if request.Slot != nil {
		identity := registered.Agent
		if identity == nil || uuid.Validate(identity.ID) != nil || uuid.Validate(identity.MachineID) != nil ||
			(c.nodeID != "" && identity.MachineID != c.nodeID) || identity.DisplayName == "" ||
			identity.Project != projectid.NormalizeIdent(project) || identity.Provider != origin.Provider || identity.Slot != *request.Slot || identity.Chat != request.Chat {
			return storage.RegisteredTarget{}, fmt.Errorf("invalid gateway agent identity for requested slot")
		}
	}
	return registered, nil
}

// Targets lists the live, explicitly registered targets for a project.
func (c *Client) Targets(ctx context.Context, project string) ([]storage.RegisteredTarget, error) {
	directory, err := c.TaskTargetDirectory(ctx, project)
	if err != nil {
		return nil, err
	}
	for _, target := range directory.Targets {
		if target.Target.Generation == "" || target.SeenAt <= 0 || target.ExpiresAt <= target.SeenAt {
			return nil, fmt.Errorf("invalid gateway target directory response")
		}
	}
	return directory.Targets, nil
}

// TaskTargetDirectory returns the live registrations and available task capacity.
func (c *Client) TaskTargetDirectory(ctx context.Context, project string) (storage.TargetDirectory, error) {
	var directory storage.TargetDirectory
	if err := c.do(ctx, http.MethodGet, taskTargetsPath(project), nil, nil, &directory); err != nil {
		return directory, err
	}
	return directory, nil
}
