package storage

import (
	"context"
	"errors"

	"github.com/nitecon/amux/worker/identity/agent"
)

type conversationFenceKey struct{}

type conversationFence struct {
	project      string
	conversation string
}

// WithConversationFence binds task mutations to the current owner of a conversation.
// The owner is rechecked in the task mutation transaction to prevent handoff races.
func WithConversationFence(ctx context.Context, project, conversation string) context.Context {
	return context.WithValue(ctx, conversationFenceKey{}, conversationFence{project: project, conversation: conversation})
}

// validateConversationOwner requires origin to be the current, unrevoked owner
// of the fenced conversation. It must run in the mutation's transaction. A
// context without a fence passes.
func validateConversationOwner(ctx context.Context, q queryer, origin *agent.Origin) error {
	fence, ok := ctx.Value(conversationFenceKey{}).(conversationFence)
	if !ok {
		return nil
	}
	if origin == nil {
		return ErrTaskOwnership
	}
	conversation, err := readConversation(ctx, q, fence.project, fence.conversation)
	if err != nil {
		if errors.Is(err, ErrConversationNotFound) {
			return ErrTaskOwnership
		}
		return err
	}
	if conversation.Owner != *origin {
		return ErrTaskOwnership
	}
	revoked, err := conversationRevoked(ctx, q, conversation.ID)
	if err != nil {
		return err
	}
	if revoked {
		return ErrTaskOwnership
	}
	return nil
}

type actionExecutionKey struct{}

type actionExecution struct {
	origin       agent.Origin
	conversation string
}

// WithActionExecution makes gateway memory transactions opened with the
// returned context validate origin again before they run, so an execution
// which lost its conversation or its presence after the request was admitted
// cannot commit.
func WithActionExecution(ctx context.Context, origin agent.Origin, conversation string) context.Context {
	return context.WithValue(ctx, actionExecutionKey{}, actionExecution{origin: origin, conversation: conversation})
}

// validateActionOwner applies the task mutation checks to an execution outside
// the task routes: the owner fence of the conversation it names, in the
// project which registered its session, then the task execution check.
func validateActionOwner(ctx context.Context, q queryer, origin agent.Origin, conversation string) (*agent.Attribution, error) {
	if conversation != "" {
		identity, err := readSessionAgent(ctx, q, origin)
		if err != nil {
			return nil, err
		}
		// Only an unenrolled connection reaches the execution check without a
		// registered session, and it has no project to fence.
		if identity != nil {
			ctx = WithConversationFence(ctx, identity.Project, conversation)
			if err := validateConversationOwner(ctx, q, &origin); err != nil {
				return nil, err
			}
		}
	}
	return readActionAttribution(ctx, q, origin)
}
