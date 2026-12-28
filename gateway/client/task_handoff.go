package client

import (
	"context"
	"fmt"
	"net/http"
	"net/url"

	"github.com/google/uuid"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tasks/platform"
	"github.com/nitecon/amux/worker/identity/agent"
	"github.com/nitecon/amux/worktrees"
)

type TaskHandoffRequest struct {
	Target storage.TaskMachineTarget `json:"target"`
	Proof  storage.TaskHandoffProof  `json:"proof"`
}

// WithPublishedCheckoutVerifier returns a client using the supplied local
// checkout verifier for handoff previews and confirmations.
func (c *Client) WithPublishedCheckoutVerifier(verify func(ctx context.Context, directory, repository, remote, branch string) (string, error)) *Client {
	copy := *c
	copy.verifyPublishedCheckout = verify
	return &copy
}

func (c *Client) publishedTaskCommit(ctx context.Context, directory, repository, remote, branch string) (string, error) {
	if c.verifyPublishedCheckout != nil {
		return c.verifyPublishedCheckout(ctx, directory, repository, remote, branch)
	}
	return worktrees.New(directory).PublishedTaskCommit(ctx, repository, remote, branch)
}

func (c *Client) SetTaskCheckoutBlock(ctx context.Context, project, id string, actor agent.Origin, reason string) error {
	path := taskPath(project) + "/" + url.PathEscape(id) + "/checkout-block"
	return c.do(ctx, http.MethodPut, path, struct {
		Reason string `json:"reason"`
	}{reason}, &actor, nil)
}

// PreviewTaskHandoff verifies the recorded branch and returns the exact
// recipient and commit for the current owner to confirm.
func (c *Client) PreviewTaskHandoff(ctx context.Context, project, id string, recipient storage.TaskMachineTarget, directory, instructions string, actor agent.Origin) (*TaskHandoffRequest, error) {
	project = projectid.NormalizeIdent(project)
	if !canonicalDelegationID(id) || !recipient.Valid() || len(instructions) > 8000 {
		return nil, fmt.Errorf("handoff requires a canonical task UUID, machine and provider and at most 8000 instruction bytes")
	}
	task, err := c.Task(ctx, project, id)
	if err != nil {
		return nil, err
	}
	if task.ID != id || task.OwnerOrigin == nil || *task.OwnerOrigin != actor ||
		(task.Status != "todo" && !storage.IsActiveTaskStatus(task.Status)) {
		return nil, storage.ErrTaskOwnership
	}
	binding, err := c.TaskCheckoutBinding(ctx, project, id)
	if err != nil {
		return nil, err
	}
	if binding == nil || !binding.Published {
		return nil, fmt.Errorf("publish the task checkout before handing off")
	}
	requiredOS, err := platform.RequiredOS(task.Labels)
	if err != nil {
		return nil, err
	}
	directoryTargets, err := c.checkoutTaskTargetDirectory(ctx, project, binding.Repository)
	if err != nil {
		return nil, err
	}
	available := false
	for _, entry := range directoryTargets.Targets {
		if recipient.Matches(entry.Agent) && (requiredOS == "" || requiredOS == entry.Target.Origin.OS) {
			available = true
			break
		}
	}
	if !available {
		return nil, fmt.Errorf("recipient machine and provider are unavailable for this project and OS")
	}
	commit, err := c.publishedTaskCommit(ctx, directory, binding.Repository, binding.Remote, binding.Branch)
	if err != nil {
		return nil, err
	}
	return &TaskHandoffRequest{Target: recipient, Proof: storage.TaskHandoffProof{
		OperationID: uuid.NewString(), Revision: task.Revision, Repository: binding.Repository,
		Remote: binding.Remote, Branch: binding.Branch, Commit: commit, Instructions: instructions,
	}}, nil
}

// ConfirmTaskHandoff rechecks a sender's checkout before settling the confirmed
// proof. If the recorded transfer already fenced this sender, the gateway can
// only replay that operation's receipt.
func (c *Client) ConfirmTaskHandoff(ctx context.Context, project, id, directory string, request TaskHandoffRequest, actor agent.Origin) (*storage.Task, error) {
	if !request.Proof.Confirmed || !canonicalDelegationID(request.Proof.OperationID) {
		return nil, fmt.Errorf("confirm the exact published commit from the handoff preview")
	}
	if !canonicalDelegationID(id) {
		return nil, fmt.Errorf("handoff requires a canonical task UUID")
	}
	task, err := c.Task(ctx, project, id)
	if err != nil {
		return nil, err
	}
	if task.OwnerOrigin != nil && *task.OwnerOrigin == actor {
		commit, err := c.publishedTaskCommit(ctx, directory, request.Proof.Repository, request.Proof.Remote, request.Proof.Branch)
		if err != nil {
			return nil, err
		}
		if commit != request.Proof.Commit || task.Revision != request.Proof.Revision {
			return nil, fmt.Errorf("task or published commit changed; request a fresh handoff preview")
		}
	}
	var result storage.Task
	path := taskPath(project) + "/" + url.PathEscape(id) + "/reassign"
	if err := c.do(ctx, http.MethodPost, path, request, &actor, &result); err != nil {
		return nil, err
	}
	if result.ID != id || result.ProjectIdent != projectid.NormalizeIdent(project) || result.Handoff == nil ||
		result.Handoff.OperationID != request.Proof.OperationID || result.Handoff.PublishedCommit != request.Proof.Commit ||
		!TaskAssignedTo(&result, request.Target) {
		return nil, fmt.Errorf("gateway returned a different handoff receipt")
	}
	return &result, nil
}
