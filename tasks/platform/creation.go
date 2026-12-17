package platform

import (
	"errors"
	"fmt"

	"github.com/nitecon/amux/worker/identity/agent"
)

// CreationRouteInputError reports an unsupported route or target shape.
type CreationRouteInputError struct {
	message string
}

func (e *CreationRouteInputError) Error() string { return e.message }

var (
	ErrCreationTargetOS       = errors.New("routing target OS does not match task labels")
	ErrCreationRemoteRequired = errors.New("explicit task route requires a project remote")
)

// ResolveCreationRoute selects the routing mode and owner. The optional readers
// verify the target and remote against the transaction that will write the task.
func ResolveCreationRoute(requestedMode *string, requiredOS string, actor *agent.Origin, projectKind string, projectHasRemote bool, readTarget func() (*agent.Origin, error), checkRemote func() error) (string, *agent.Origin, error) {
	mode := "auto"
	var owner *agent.Origin
	if requestedMode != nil {
		mode = *requestedMode
	}
	switch mode {
	case "auto", "unassigned", "broadcast":
		if readTarget != nil {
			return "", nil, &CreationRouteInputError{"target is only valid for session routing"}
		}
	case "session":
		if readTarget == nil {
			return "", nil, &CreationRouteInputError{"session routing requires a target"}
		}
		target, err := readTarget()
		if err != nil {
			return "", nil, err
		}
		if requiredOS != "" && requiredOS != target.OS {
			return "", nil, ErrCreationTargetOS
		}
		owner = target
	default:
		return "", nil, &CreationRouteInputError{fmt.Sprintf("unsupported task routing mode %q", mode)}
	}
	if checkRemote != nil {
		if err := checkRemote(); err != nil {
			return "", nil, err
		}
	} else if mode != "auto" && (projectKind != "adhoc" || projectHasRemote) {
		return "", nil, ErrCreationRemoteRequired
	}
	if mode == "auto" && actor != nil && (requiredOS == "" || requiredOS == actor.OS) {
		owner = actor
	}
	return mode, owner, nil
}
