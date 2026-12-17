package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nitecon/amux/providers"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/conversation"
	"github.com/nitecon/amux/worktrees"
)

func TestPoolReassignedTaskResumesExistingNativeSession(t *testing.T) {
	t.Run("adhoc", func(t *testing.T) { testPoolReassignedTaskResumesExistingNativeSession(t, false) })
	t.Run("repository pending work", func(t *testing.T) { testPoolReassignedTaskResumesExistingNativeSession(t, true) })
}

func testPoolReassignedTaskResumesExistingNativeSession(t *testing.T, repository bool) {
	t.Helper()
	setupCtx := t.Context()
	remoteName := ""
	if repository {
		remoteName = "github.com/example/native-pool"
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
	}
	remote, local, client, host, pool, _ := poolRegistrationFixture(t, setupCtx, remoteName, repository, http.DefaultTransport)
	defer remote.Close()
	defer local.Close()
	defer host.Close()
	defer host.Config.Handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	if repository {
		origin := t.TempDir()
		runGit(t, origin, "init", "--bare", "--initial-branch=main")
		runGit(t, pool.Directory, "symbolic-ref", "HEAD", "refs/heads/main")
		runGit(t, pool.Directory, "config", "url."+filepath.ToSlash(origin)+".insteadOf", "git@github.com:example/native-pool.git")
		if err := os.WriteFile(filepath.Join(pool.Directory, "marker"), []byte("initial\n"), 0600); err != nil {
			t.Fatal(err)
		}
		runGit(t, pool.Directory, "add", "marker")
		runGit(t, pool.Directory, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "-m", "base")
		runGit(t, pool.Directory, "push", "origin", "main")
	}
	task, err := remote.InsertTask(setupCtx, storage.TaskInsert{Project: pool.Project, Title: "Reassigned task", Reporter: "fixture"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sessions := make(chan *poolFixtureSession, 2)
	opened := make(chan storage.WorkerRun, 2)
	open := func(ctx context.Context, run storage.WorkerRun, sink conversation.Sink) (providers.Session, error) {
		release := make(chan struct{})
		close(release)
		session := &poolFixtureSession{done: make(chan struct{}), sink: sink, started: make(chan string, 1), release: release}
		if err := sink(ctx, conversation.Event{Kind: "session_ready", SessionID: "pool-native"}); err != nil {
			return nil, err
		}
		opened <- run
		sessions <- session
		return session, nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	poolCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		defer close(done)
		done <- RunPool(poolCtx, PoolConfig{Store: local, Client: client, PoolID: pool.ID, Open: open, PollInterval: 10 * time.Millisecond, HeartbeatInterval: 20 * time.Millisecond})
	}()
	defer func() {
		stop()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			stacks := make([]byte, 1<<20)
			n := runtime.Stack(stacks, true)
			t.Errorf("pool shutdown timed out; goroutines:\n%s", stacks[:n])
		}
	}()
	wait := func(name string, check func() (bool, error)) {
		t.Helper()
		for {
			ok, err := check()
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if ok {
				return
			}
			select {
			case err := <-done:
				t.Fatalf("pool stopped during %s: %v", name, err)
			case <-ctx.Done():
				t.Fatalf("waiting for %s: %v", name, ctx.Err())
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	wait("presence", func() (bool, error) { p, err := remote.Presence(ctx, pool.Project); return len(p) > 0, err })
	if err := remote.ReconcileAssignments(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	wait("first provider", func() (bool, error) { return len(opened) > 0, nil })
	first := <-opened
	firstSession := <-sessions
	select {
	case <-firstSession.started:
	case <-ctx.Done():
		t.Fatal("first prompt missing")
	}
	wait("native session persisted", func() (bool, error) {
		c, err := client.Conversation(ctx, pool.Project, first.ConversationID)
		return err == nil && c.NativeSessionID == "pool-native", err
	})
	detail, err := remote.Task(ctx, pool.Project, task.ID)
	if err != nil || detail.Task.OwnerOrigin == nil {
		t.Fatalf("owner: %+v %v", detail, err)
	}
	action := "Review submitted work"
	if _, err := remote.UpdateTaskWorkflow(ctx, pool.Project, task.ID, storage.TaskWorkflowUpdate{Status: "user_review", ReviewAction: &action, Changeset: json.RawMessage("null")}, detail.Task.OwnerOrigin); err != nil {
		t.Fatal(err)
	}
	wait("slot released", func() (bool, error) {
		slots, err := local.WorkerPoolSlots(ctx, pool.ID)
		return err == nil && len(slots) == 1 && slots[0].RunID == "", err
	})
	history, err := local.WorkerRun(ctx, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if repository {
		if filepath.Base(first.Directory) != task.ID || !worktrees.New(first.Directory).IsManagedWorktree(ctx) {
			t.Fatalf("first provider checkout: %s", first.Directory)
		}
		if err := os.WriteFile(filepath.Join(first.Directory, "marker"), []byte("pending same-session work\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := client.ResumeTask(ctx, pool.Project, task.ID); err != nil {
		t.Fatal(err)
	}
	wait("idle owner", func() (bool, error) {
		p, err := remote.Presence(ctx, pool.Project)
		for _, v := range p {
			if v.State == "idle" && !v.Busy && v.AutoAssign {
				return true, nil
			}
		}
		return false, err
	})
	if err := remote.ReconcileAssignments(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	wait("reassigned provider", func() (bool, error) {
		if len(opened) > 0 {
			return true, nil
		}
		if repository {
			detail, err := remote.Task(ctx, pool.Project, task.ID)
			if err != nil {
				return false, err
			}
			if detail.Task.CheckoutBlock != nil {
				if detail.Task.OwnerOrigin == nil || detail.Task.OwnerOrigin.SessionID != first.Owner.SessionID {
					return false, fmt.Errorf("blocked assignment changed session owner: %+v", detail.Task.OwnerOrigin)
				}
				thread, err := client.Conversation(ctx, pool.Project, first.ConversationID)
				if err != nil || thread == nil || thread.NativeSessionID != "pool-native" {
					return false, fmt.Errorf("blocked assignment lost native session: %+v %v", thread, err)
				}
				body, err := os.ReadFile(filepath.Join(first.Directory, "marker"))
				if err != nil || string(body) != "pending same-session work\n" {
					return false, fmt.Errorf("blocked checkout changed pending file: %q %v", body, err)
				}
				return false, fmt.Errorf("provider blocked before open: %s", *detail.Task.CheckoutBlock)
			}
		}
		return false, nil
	})
	second := <-opened
	secondSession := <-sessions
	if repository {
		body, err := os.ReadFile(filepath.Join(second.Directory, "marker"))
		if second.Directory != first.Directory || err != nil || string(body) != "pending same-session work\n" {
			t.Fatalf("resumed checkout %s: %q %v", second.Directory, body, err)
		}
		if other, err := worktrees.New(second.Directory).LockCheckout(); err == nil {
			other.Close()
			t.Fatal("provider opened without checkout lease")
		}
	}
	if second.ID == first.ID || second.ConversationID != first.ConversationID || second.NativeSessionID != "pool-native" || second.Owner.SessionID != first.Owner.SessionID || second.Owner.InstanceID == first.Owner.InstanceID {
		t.Fatalf("wrong resumed run: first=%+v second=%+v", first, second)
	}
	select {
	case prompt := <-secondSession.started:
		if !strings.Contains(prompt, task.ID) {
			t.Fatalf("reassignment prompt: %q", prompt)
		}
	case <-ctx.Done():
		t.Fatal("reassignment prompt missing")
	}
	saved, err := local.WorkerRun(ctx, first.ID)
	if err != nil || !reflect.DeepEqual(saved, history) {
		t.Fatalf("history changed: before=%+v after=%+v error=%v", history, saved, err)
	}
}
