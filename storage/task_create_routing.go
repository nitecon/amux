package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nitecon/amux/tasks/platform"
	"github.com/nitecon/amux/worker/identity/agent"
)

// TaskRouting selects how newly created work is exposed to agents. A session
// route carries the exact registered execution identity from the task-targets
// directory.
type TaskRouting struct {
	Mode   string                    `json:"mode"`
	Target *RegisteredTargetIdentity `json:"target,omitempty"`
}

func taskCreationRouting(ctx context.Context, tx queryer, project *Project, canonicalRemote *string, requiredOS string, requested *TaskRouting, actor *agent.Origin) (json.RawMessage, *agent.Origin, error) {
	var routing TaskRouting
	var requestedMode *string
	if requested != nil {
		routing = *requested
		requestedMode = &routing.Mode
	}
	var readTarget func() (*agent.Origin, error)
	if routing.Target != nil {
		readTarget = func() (*agent.Origin, error) {
			return validateRegisteredTaskTarget(ctx, tx, project.Ident, routing.Target, nil, time.Now())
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
