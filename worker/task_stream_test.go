package worker

import (
	"context"
	"testing"
	"time"

	"github.com/nitecon/amux/storage"
)

func TestAssignmentStreamBootstrapsAlreadyOwnedTasks(t *testing.T) {
	ctx := t.Context()
	remote, local, client, _, pool, slot := poolRegistrationFixture(t, ctx, "", false, nil)
	task, err := remote.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: "Already assigned", Reporter: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := remote.TransitionTask(ctx, pool.Project, task.ID, "in_progress", &slot.Owner); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	done := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		<-done
	})
	changes := local.WorkerTaskChanges()
	go func() {
		defer close(done)
		WatchAssignments(ctx, local, client)
	}()

	select {
	case <-changes:
	case <-ctx.Done():
		t.Fatal("current assignment was skipped at the stream boundary")
	}
	pending, err := local.PendingWorkerTask(ctx, client.Endpoint(), pool.Project, slot.Owner)
	if err != nil {
		t.Fatal(err)
	}
	if pending.TaskID != task.ID {
		t.Errorf("pending assignment\n Recv: %#v\n Want: %#v", pending.TaskID, task.ID)
	}
}
