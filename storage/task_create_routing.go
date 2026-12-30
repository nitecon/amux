package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nitecon/amux/tasks/platform"
	"github.com/nitecon/amux/worker/identity/agent"
)

// TaskMachineTarget selects a worker pool independently of its slot sessions.
type TaskMachineTarget struct {
	MachineID string `json:"machine_id"`
	Provider  string `json:"provider"`
}

// TaskRouting selects how newly created work is exposed to agents.
type TaskRouting struct {
	Mode            string             `json:"mode"`
	Target          *TaskMachineTarget `json:"target,omitempty"`
	RequireCheckout bool               `json:"require_checkout,omitempty"`
	// Hostname limits an automatically routed task to the task agents of one
	// machine. Schedules set it; a task created by a caller never carries it.
	Hostname string `json:"hostname,omitempty"`
}

// sessionTaskRouting is an internal reservation for an existing execution.
type sessionTaskRouting struct {
	Mode     string                    `json:"mode"`
	Target   *RegisteredTargetIdentity `json:"target,omitempty"`
	Hostname string                    `json:"hostname,omitempty"`
}

func taskCreationRouting(ctx context.Context, tx *sql.Tx, project *Project, canonicalRemote *string, requiredOS string, requested *TaskRouting, actor *agent.Origin) (json.RawMessage, *agent.Origin, error) {
	var routing TaskRouting
	var requestedMode *string
	if requested != nil {
		routing = *requested
		routing.Hostname = ""
		routing.RequireCheckout = false
		requestedMode = &routing.Mode
	}
	var readTarget func() (*agent.Origin, error)
	if routing.Target != nil {
		readTarget = func() (*agent.Origin, error) {
			return registeredMachineOrigin(ctx, tx, project.Ident, *routing.Target, requiredOS, time.Now())
		}
	}
	var checkRemote func() error
	if canonicalRemote != nil {
		checkRemote = func() error {
			_, err := validateTargetProjectBinding(project, canonicalRemote)
			return err
		}
	}
	// A task queued by an amux agent waits for a task agent of its own. Only an
	// unregistered execution keeps the task it creates.
	creator := actor
	if actor != nil {
		registered, err := readRegisteredAgentForSession(ctx, tx, project.Ident, *actor)
		if err != nil {
			return nil, nil, err
		}
		if registered != nil {
			creator = nil
		}
	}
	mode, owner, err := platform.ResolveCreationRoute(requestedMode, requiredOS, creator, project.Kind, project.CanonicalRemote != nil, readTarget, checkRemote)
	if err != nil {
		var input *platform.CreationRouteInputError
		switch {
		case errors.As(err, &input):
			return nil, nil, fmt.Errorf("%w: %s", ErrTaskMetadataInput, input)
		case errors.Is(err, platform.ErrCreationTargetOS):
			return nil, nil, fmt.Errorf("%w: %s", ErrTaskConflict, err)
		case errors.Is(err, platform.ErrCreationRemoteRequired):
			return nil, nil, ErrTargetBinding
		default:
			return nil, nil, err
		}
	}
	if err := rejectChatOwner(ctx, tx, owner); err != nil {
		return nil, nil, err
	}
	routing.Mode = mode
	encoded, err := json.Marshal(routing)
	if err != nil {
		return nil, nil, err
	}
	return encoded, owner, nil
}

func (target TaskMachineTarget) Matches(identity *agent.Registered) bool {
	return identity != nil && !identity.Chat && identity.MachineID == target.MachineID && identity.Provider == target.Provider
}

func (target TaskMachineTarget) Valid() bool {
	return strings.TrimSpace(target.MachineID) == target.MachineID && target.MachineID != "" &&
		strings.TrimSpace(target.Provider) == target.Provider && target.Provider != ""
}

func registeredMachineOrigin(ctx context.Context, tx *sql.Tx, project string, target TaskMachineTarget, requiredOS string, now time.Time) (*agent.Origin, error) {
	if !target.Valid() {
		return nil, fmt.Errorf("%w: machine and provider are required", ErrTaskMetadataInput)
	}
	directory, err := readTargetDirectory(ctx, tx, project, now)
	if err != nil {
		return nil, err
	}
	for _, entry := range directory.Targets {
		if target.Matches(entry.Agent) && (requiredOS == "" || requiredOS == entry.Target.Origin.OS) {
			return &entry.Target.Origin, nil
		}
	}
	return nil, fmt.Errorf("%w: machine and provider are unavailable for this project and OS", ErrTaskConflict)
}

func matchesTaskMachineRoute(ctx context.Context, q queryer, task Task, origin *agent.Origin) (bool, error) {
	var routing TaskRouting
	if err := json.Unmarshal(task.Routing, &routing); err != nil || routing.Mode != "machine" {
		return true, nil
	}
	if origin == nil || routing.Target == nil || origin.Provider != routing.Target.Provider {
		return false, nil
	}
	identity, err := readRegisteredAgentForSession(ctx, q, task.ProjectIdent, *origin)
	return routing.Target.Matches(identity), err
}

// taskRoutingHostname is the machine a schedule limits the task to, or empty.
func taskRoutingHostname(raw json.RawMessage) string {
	var routing TaskRouting
	_ = json.Unmarshal(raw, &routing)
	return routing.Hostname
}

// onRoutedMachine reports whether a session on hostname may take the task.
func onRoutedMachine(raw json.RawMessage, hostname *string) bool {
	routed := taskRoutingHostname(raw)
	return routed == "" || machineKey(hostname) == machineKey(&routed)
}

// autoRoutingSQL returns a task to automatic routing and keeps the machine its
// schedule names.
const autoRoutingSQL = `CASE WHEN json_valid(routing_json) THEN
 CASE WHEN COALESCE(json_extract(routing_json,'$.hostname'),'')<>'' THEN json_object('mode','auto','hostname',json_extract(routing_json,'$.hostname'))
 ELSE '{"mode":"auto"}' END ELSE '{"mode":"auto"}' END`
