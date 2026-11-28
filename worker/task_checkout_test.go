package worker

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/conversation"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/providers"
	"github.com/nitecon/amux/storage"
)

func TestNativeWorkerOpensPublishedTaskWorktree(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	remote, local, client, host, pool, slot := poolRegistrationFixture(t, ctx, "github.com/example/native-pool", true, http.DefaultTransport)
	defer remote.Close()
	defer local.Close()
	defer host.Close()
	defer host.Config.Handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())

	origin := t.TempDir()
	runGit(t, origin, "init", "--bare", "--initial-branch=main")
	runGit(t, pool.Directory, "symbolic-ref", "HEAD", "refs/heads/main")
	runGit(t, pool.Directory, "config", "url."+filepath.ToSlash(origin)+".insteadOf", "git@github.com:example/native-pool.git")
	runGit(t, pool.Directory, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "initial commit")
	runGit(t, pool.Directory, "push", "origin", "main")
	task, err := remote.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: "use a worktree", Reporter: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = remote.TransitionTask(ctx, pool.Project, task.ID, "in_progress", &slot.Owner); err != nil {
		t.Fatal(err)
	}
	conv, err := remote.CreateConversation(ctx, pool.Project, task.ID, &slot.Owner)
	if err != nil {
		t.Fatal(err)
	}
	run := storage.WorkerRun{ID: uuid.NewString(), Server: host.URL, Project: pool.Project, ConversationID: conv.ID, Directory: pool.Directory, Owner: slot.Owner}
	if err = local.SaveWorkerRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	opened := errors.New("provider fixture has opened")
	err = Run(ctx, Config{Store: local, Client: client, RunID: run.ID, Open: func(ctx context.Context, run storage.WorkerRun, _ conversation.Sink) (providers.Session, error) {
		if filepath.Base(run.Directory) != task.ID || !projectid.IsManagedWorktree(ctx, run.Directory) {
			t.Fatalf("provider opened in the wrong directory: %s", run.Directory)
		}
		if lease, err := projectid.LockCheckout(run.Directory); err == nil {
			_ = lease.Close()
			t.Fatal("provider opened without its checkout lease")
		}
		binding, err := remote.TaskCheckoutBinding(ctx, pool.Project, task.ID)
		if err != nil || binding == nil || !binding.Published || binding.Branch != "amux/"+task.ID {
			t.Fatalf("provider started before its branch was published: %+v, %v", binding, err)
		}
		return nil, opened
	}})
	if !errors.Is(err, opened) {
		t.Fatalf("provider did not open: %v", err)
	}
}

func TestLargeCheckoutObservationAppliesToOtherHostAndTask(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	remote, local, client, host, pool, slot := poolRegistrationFixture(t, ctx, "github.com/example/native-pool", true, http.DefaultTransport)
	defer remote.Close()
	defer local.Close()
	defer host.Close()
	defer host.Config.Handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())

	origin := t.TempDir()
	working := pool.Directory
	runGit(t, origin, "init", "--bare", "--initial-branch=main")
	runGit(t, working, "symbolic-ref", "HEAD", "refs/heads/main")
	runGit(t, working, "config", "url."+filepath.ToSlash(origin)+".insteadOf", "git@github.com:example/native-pool.git")
	runGit(t, working, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "initial commit")
	runGit(t, working, "push", "origin", "main")
	small := filepath.Join(t.TempDir(), "second-host")
	runGit(t, filepath.Dir(small), "clone", origin, small)
	small, err := filepath.EvalSymlinks(small)
	if err != nil {
		t.Fatal(err)
	}
	runGit(t, small, "config", "url."+filepath.ToSlash(origin)+".insteadOf", "git@github.com:example/native-pool.git")
	runGit(t, small, "remote", "set-url", "origin", "git@github.com:example/native-pool.git")
	prior, err := remote.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: "preexisting worktree", Reporter: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := remote.TransitionTask(ctx, pool.Project, prior.ID, "in_progress", &slot.Owner); err != nil {
		t.Fatal(err)
	}
	priorBinding := storage.TaskCheckoutBinding{
		Repository: "github.com/example/native-pool", Remote: "origin", DefaultBranch: "main",
		Branch: "amux/" + prior.ID, Prefix: "amux/", Published: true,
	}
	if _, err := remote.BindTaskCheckout(ctx, pool.Project, prior.ID, priorBinding, &slot.Owner); err != nil {
		t.Fatal(err)
	}
	lfs := t.TempDir()
	runGit(t, working, "config", "lfs.storage", lfs)
	object, err := os.Create(filepath.Join(lfs, "git-lfs-data"))
	if err != nil {
		t.Fatal(err)
	}
	if err := object.Truncate(projectid.DefaultMaxRepositoryBytes + 1); err != nil {
		t.Fatal(err)
	}
	if err := object.Close(); err != nil {
		t.Fatal(err)
	}

	first, err := remote.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: "first host", Reporter: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	firstLease, err := reserveLargeCheckout(ctx, client, pool.Project, working, first.ID, slot.Owner)
	if err != nil || firstLease == nil {
		t.Fatalf("large host did not reserve its default checkout: %v, %v", firstLease, err)
	}
	defer firstLease.Close()
	second, err := remote.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: "second host", Reporter: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if secondLease, err := reserveLargeCheckout(ctx, client, pool.Project, working, second.ID, slot.Owner); err == nil || secondLease != nil {
		t.Fatalf("second task obtained the busy checkout: %v, %v", secondLease, err)
	}
	if above, err := projectid.RepositoryExceedsLimit(ctx, small, projectid.DefaultMaxRepositoryBytes); err != nil || above {
		t.Fatalf("second host fixture is not a small clone: %v, %v", above, err)
	}
	secondLease, err := reserveLargeCheckout(ctx, client, pool.Project, small, second.ID, slot.Owner)
	if err != nil || secondLease == nil {
		t.Fatalf("small host did not obey the project policy: %v, %v", secondLease, err)
	}
	defer secondLease.Close()
	if _, err := remote.TransitionTask(ctx, pool.Project, second.ID, "in_progress", &slot.Owner); err != nil {
		t.Fatal(err)
	}
	project, err := checkoutProject(ctx, client, pool.Project)
	if err != nil || project == nil {
		t.Fatalf("second host could not load the project policy: %v, %v", project, err)
	}
	run := storage.WorkerRun{Project: pool.Project, Directory: small, Owner: slot.Owner}
	task, err := client.Task(ctx, pool.Project, second.ID)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := provisionTaskCheckout(ctx, client, &run, project, task, secondLease)
	if err != nil || lease != nil || !run.LargeRepository || run.Directory != small {
		t.Fatalf("second host did not provision on default: run=%+v lease=%v err=%v", run, lease, err)
	}
	binding, err := remote.TaskCheckoutBinding(ctx, pool.Project, second.ID)
	if err != nil || binding == nil || !binding.LargeRepository || binding.Branch != "main" || !binding.Published {
		t.Fatalf("second task has the wrong branch binding: %+v, %v", binding, err)
	}
	priorTask, err := client.Task(ctx, pool.Project, prior.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provisionTaskCheckout(ctx, client, &run, project, priorTask, nil); err == nil || !strings.Contains(err.Error(), priorBinding.Branch) {
		t.Fatalf("existing small binding did not report that its branch needs resolution: %v", err)
	}
	recorded, err := remote.TaskCheckoutBinding(ctx, pool.Project, prior.ID)
	if err != nil || recorded == nil || *recorded != priorBinding {
		t.Fatalf("large repository policy changed an existing branch binding: %+v, %v", recorded, err)
	}
}
