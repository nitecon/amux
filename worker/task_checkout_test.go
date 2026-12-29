package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/auth"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/providers"
	"github.com/nitecon/amux/providers/codex"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tools"
	"github.com/nitecon/amux/worker/conversation"
	"github.com/nitecon/amux/worktrees"
)

const poolFixtureUpstream = "github.com/example/native-pool"

func fixturePresenceCheckout(upstream string) presenceCheckoutResolver {
	return func(ctx context.Context, directory string) (projectid.Identity, error) {
		if err := ctx.Err(); err != nil {
			return projectid.Identity{}, err
		}
		return projectid.FromParts(directory, upstream)
	}
}

// workerCheckoutFixture models the Git effects workers consume. It uses real
// checkout directories and file leases so the provider observes their lifetimes.
type workerCheckoutFixture struct {
	mu       sync.Mutex
	sources  map[string]bool
	managed  map[string]worktrees.TaskCheckoutRequest
	files    map[string]string
	revision string
}

func newWorkerCheckoutFixture(t *testing.T, files map[string]string, sources map[string]bool) *workerCheckoutFixture {
	t.Helper()
	roots := make(map[string]bool, len(sources))
	for directory, large := range sources {
		root, err := projectid.CanonicalDirectory(directory)
		if err != nil {
			t.Fatal(err)
		}
		roots[root] = large
	}
	return &workerCheckoutFixture{files: files, sources: roots, managed: make(map[string]worktrees.TaskCheckoutRequest)}
}

func (f *workerCheckoutFixture) ops() taskCheckoutOps {
	return taskCheckoutOps{
		resolve: func(ctx context.Context, directory string) (projectid.Identity, error) {
			if err := ctx.Err(); err != nil {
				return projectid.Identity{}, err
			}
			identity, err := projectid.FromParts(directory, poolFixtureUpstream)
			if err != nil {
				return projectid.Identity{}, err
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if _, exists := f.sources[identity.Directory]; !exists {
				if _, managed := f.managed[identity.Directory]; !managed {
					return projectid.Identity{}, fmt.Errorf("no fixture checkout at %s", directory)
				}
			}
			return identity, nil
		},
		repository: func(directory string) taskCheckoutRepository {
			return fixtureCheckoutRepository{f, directory}
		},
	}
}

func (f *workerCheckoutFixture) isManaged(_ context.Context, directory string) bool {
	path, err := projectid.CanonicalDirectory(directory)
	if err != nil {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.managed[path]
	return ok
}

func (f *workerCheckoutFixture) Resolve(ctx context.Context, directory string) (projectid.Identity, error) {
	return f.ops().resolve(ctx, directory)
}

func (f *workerCheckoutFixture) Observe(ctx context.Context, directory string, args ...string) (string, error) {
	if _, err := f.Resolve(ctx, directory); err != nil {
		return "", err
	}
	switch strings.Join(args, " ") {
	case "rev-parse HEAD":
		if f.revision != "" {
			return f.revision, nil
		}
		return strings.Repeat("a", 40), nil
	case "remote get-url origin":
		return "https://" + poolFixtureUpstream + ".git", nil
	default:
		return "", fmt.Errorf("unexpected fixture Git observation %q", args)
	}
}

func (f *workerCheckoutFixture) ReadIndex(ctx context.Context, directory string, args ...string) ([]byte, error) {
	if _, err := f.Resolve(ctx, directory); err != nil {
		return nil, err
	}
	if slices.Equal(args, []string{"ls-files", "-z", "--cached", "--", "."}) {
		names := make([]string, 0, len(f.files))
		for name := range f.files {
			names = append(names, name+"\x00")
		}
		slices.Sort(names)
		return []byte(strings.Join(names, "")), nil
	}
	return nil, fmt.Errorf("unexpected fixture Git index read %q", args)
}

type fixtureCheckoutRepository struct {
	fixture   *workerCheckoutFixture
	directory string
}

func (r fixtureCheckoutRepository) MainCheckoutDirectory(ctx context.Context) (string, error) {
	return r.directory, ctx.Err()
}

func (r fixtureCheckoutRepository) RepositoryExceedsLimit(ctx context.Context, _ int64) (bool, error) {
	return r.fixture.sources[r.directory], ctx.Err()
}

func (r fixtureCheckoutRepository) ReserveDefaultCheckout(ctx context.Context, branch string) (*os.File, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if branch != "main" {
		return nil, fmt.Errorf("fixture default branch is main, got %q", branch)
	}
	return worktrees.New(r.directory).LockCheckout()
}

func (r fixtureCheckoutRepository) RemoteDefaultBranch(ctx context.Context) (string, error) {
	return "main", ctx.Err()
}

func (r fixtureCheckoutRepository) ValidatePushRepository(ctx context.Context, remote string) error {
	if remote != poolFixtureUpstream {
		return fmt.Errorf("fixture push target does not match %q", remote)
	}
	return ctx.Err()
}

func (r fixtureCheckoutRepository) ValidateTaskBranch(ctx context.Context, branch string) error {
	if branch != "main" && !strings.HasPrefix(branch, "amux/") {
		return fmt.Errorf("unexpected fixture branch %q", branch)
	}
	return ctx.Err()
}

func (r fixtureCheckoutRepository) EnsureTaskCheckout(ctx context.Context, request worktrees.TaskCheckoutRequest) (*os.File, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if request.LargeRepository {
		return r.ReserveDefaultCheckout(ctx, request.Branch)
	}
	lease, err := worktrees.New(request.Path).LockCheckout()
	if err != nil {
		return nil, err
	}
	if err := r.prepareManaged(request); err != nil {
		return nil, errors.Join(err, lease.Close())
	}
	return lease, nil
}

// AdoptTaskCheckout keeps the fixture strict: it offers no worktree it could not prepare.
func (r fixtureCheckoutRepository) AdoptTaskCheckout(_ context.Context, _ worktrees.TaskCheckoutRequest, reason error) (*os.File, error) {
	return nil, reason
}

func (r fixtureCheckoutRepository) prepareManaged(request worktrees.TaskCheckoutRequest) error {
	f := r.fixture
	f.mu.Lock()
	defer f.mu.Unlock()
	parent, err := projectid.CanonicalDirectory(filepath.Dir(request.Path))
	if err != nil {
		return err
	}
	path := filepath.Join(parent, filepath.Base(request.Path))
	if previous, exists := f.managed[path]; exists {
		if previous.Branch != request.Branch {
			return fmt.Errorf("fixture checkout branch changed from %s to %s", previous.Branch, request.Branch)
		}
		if request.OwnedFollowUp && request.Published {
			return nil
		}
		for name, original := range f.files {
			body, err := os.ReadFile(filepath.Join(request.Path, name))
			if err != nil {
				return err
			}
			if string(body) != original {
				return errors.New("fixture checkout has pending changes")
			}
		}
		return nil
	}
	if err := os.Mkdir(request.Path, 0700); err != nil {
		return err
	}
	for name, body := range f.files {
		if err := os.WriteFile(filepath.Join(request.Path, name), []byte(body), 0600); err != nil {
			return err
		}
	}
	f.managed[path] = request
	return nil
}

func (r fixtureCheckoutRepository) UpdateReservedDefaultCheckout(ctx context.Context, request worktrees.TaskCheckoutRequest, lease *os.File) error {
	if request.Path != r.directory || request.Branch != "main" || !request.LargeRepository || lease == nil {
		return fmt.Errorf("unexpected fixture default checkout reservation for %+v", request)
	}
	if _, err := lease.Stat(); err != nil {
		return err
	}
	return ctx.Err()
}

func realManagedCheckout(ctx context.Context, directory string) bool {
	return worktrees.New(directory).IsManagedWorktree(ctx)
}

func TestNativeWorkerOpensPublishedTaskWorktree(t *testing.T) {
	for _, realGit := range []bool{false, true} {
		name := "checkout fixture"
		if realGit {
			name = "real Git"
		}
		t.Run(name, func(t *testing.T) {
			if realGit && os.Getenv("AMUX_INTEGRATION") != "1" {
				t.Skip("set AMUX_INTEGRATION=1 to exercise real Git")
			}
			testNativeWorkerOpensPublishedTaskWorktree(t, realGit)
		})
	}
}

func testNativeWorkerOpensPublishedTaskWorktree(t *testing.T, realGit bool) {
	ctx := t.Context()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	remote, local, client, host, pool, slot := poolRegistrationFixture(t, ctx, "github.com/example/native-pool", realGit, http.DefaultTransport)
	defer remote.Close()
	defer local.Close()
	defer host.Close()
	defer host.Config.Handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())

	var checkouts taskCheckoutOps
	isManaged := realManagedCheckout
	if !realGit {
		fixture := newWorkerCheckoutFixture(t, map[string]string{"pending-work": "initial\n"}, map[string]bool{pool.Directory: false})
		checkouts, isManaged = fixture.ops(), fixture.isManaged
	} else {
		origin := t.TempDir()
		runGit(t, origin, "init", "--bare", "--initial-branch=main")
		runGit(t, pool.Directory, "symbolic-ref", "HEAD", "refs/heads/main")
		runGit(t, pool.Directory, "config", "url."+filepath.ToSlash(origin)+".insteadOf", "git@github.com:example/native-pool.git")
		if err := os.WriteFile(filepath.Join(pool.Directory, "pending-work"), []byte("initial\n"), 0600); err != nil {
			t.Fatal(err)
		}
		runGit(t, pool.Directory, "add", "pending-work")
		runGit(t, pool.Directory, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "initial commit")
		runGit(t, pool.Directory, "push", "origin", "main")
	}
	task, err := remote.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: "use a worktree", Reporter: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = remote.TransitionTask(ctx, pool.Project, task.ID, "in_progress", &slot.Owner); err != nil {
		t.Fatal(err)
	}
	if _, err := remote.AskTaskQuestion(ctx, pool.Project, task.ID, storage.CheckoutBlockQuestion("origin was temporarily unavailable"), nil, &slot.Owner); err != nil {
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
	var taskDirectory string
	timeout := 15 * time.Second
	if realGit {
		timeout = time.Minute
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	err = Run(runCtx, Config{Store: local, Client: client, RunID: run.ID, taskCheckouts: checkouts, Open: func(ctx context.Context, run storage.WorkerRun, _ conversation.Sink) (providers.Session, error) {
		taskDirectory = run.Directory
		if filepath.Base(run.Directory) != task.ID || !isManaged(ctx, run.Directory) {
			t.Fatalf("provider opened in the wrong directory: %s", run.Directory)
		}
		if lease, err := worktrees.New(run.Directory).LockCheckout(); err == nil {
			_ = lease.Close()
			t.Fatal("provider opened without its checkout lease")
		}
		binding, err := remote.TaskCheckoutBinding(ctx, pool.Project, task.ID)
		if err != nil || binding == nil || !binding.Published || binding.Branch != "amux/"+task.ID {
			t.Fatalf("provider started before its branch was published: %+v, %v", binding, err)
		}
		detail, err := remote.Task(ctx, pool.Project, task.ID)
		if err != nil || detail.Task.WaitingOnUser {
			t.Fatalf("provider started before the obsolete checkout question cleared: %+v, %v", detail, err)
		}
		return nil, opened
	}})
	if !errors.Is(err, opened) {
		t.Fatalf("provider did not open: run error = %v, context error = %v", err, runCtx.Err())
	}
	saved, err := local.WorkerRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	saved.NativeSessionID = "fixture-native-session"
	if _, err := remote.BindThreadSession(ctx, pool.Project, conv.ID, saved.NativeSessionID, saved.ThreadGeneration, &saved.Owner, ""); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(taskDirectory, "pending-work"), []byte("same task pending work\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"missing session", "different session", "different generation"} {
		t.Run("new assignment with "+mode, func(t *testing.T) {
			if !realGit {
				t.Skip("the fixture repository offers no worktree it could not prepare")
			}
			attempt := *saved
			switch mode {
			case "missing session":
				attempt.NativeSessionID = ""
			case "different session":
				attempt.NativeSessionID = "other-session"
			case "different generation":
				attempt.ThreadGeneration++
			}
			ctx, cancel := context.WithTimeout(t.Context(), timeout)
			defer cancel()
			// The new agent starts in the worktree as it is and is told what Amux found.
			lease, err := checkouts.taskCheckout(ctx, client, &attempt, nil, false)
			if err != nil {
				t.Fatalf("new assignment on a dirty checkout\n Recv: %v\n Want a worktree", err)
			}
			lease.Close()
			if note := worktrees.New(taskDirectory).CheckoutNote(ctx); !strings.Contains(note, "pending changes") {
				t.Fatalf("note for the new agent\n Recv: %q\n Want the pending changes named", note)
			}
			body, err := os.ReadFile(filepath.Join(taskDirectory, "pending-work"))
			if err != nil || string(body) != "same task pending work\n" {
				t.Fatalf("new assignment changed work: %q %v", body, err)
			}
		})
	}
	t.Run("new assignment with different owner", func(t *testing.T) {
		attempt := *saved
		attempt.Owner.SessionID = uuid.NewString()
		lease, err := checkouts.taskCheckout(t.Context(), client, &attempt, nil, false)
		if lease != nil {
			lease.Close()
		}
		if !errors.Is(err, storage.ErrTaskOwnership) {
			t.Fatalf("different owner accepted: %v", err)
		}
	})
	t.Run("follow-up while active", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		attempt := *saved
		lease, err := checkouts.taskCheckout(ctx, client, &attempt, nil, true)
		if err != nil {
			t.Fatalf("active follow-up: %v", err)
		}
		if lease == nil {
			t.Fatal("active follow-up did not reserve checkout")
		}
		defer lease.Close()
		body, err := os.ReadFile(filepath.Join(attempt.Directory, "pending-work"))
		if err != nil || string(body) != "same task pending work\n" {
			t.Fatalf("active follow-up changed pending work: %q %v", body, err)
		}
	})
	review := "Confirm this result."
	if _, err := remote.UpdateTaskWorkflow(ctx, pool.Project, task.ID, storage.TaskWorkflowUpdate{Status: "user_review", ReviewAction: &review, Changeset: json.RawMessage("null")}, &saved.Owner); err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{"user_review", "done"} {
		if status == "done" {
			if _, err := remote.UpdateTaskWorkflow(ctx, pool.Project, task.ID, storage.TaskWorkflowUpdate{Status: "done", Policy: storage.TaskTransitionPolicy{HumanRequest: true}}, nil); err != nil {
				t.Fatal(err)
			}
		}
		t.Run("follow-up in "+status, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			stale := *saved
			stale.ThreadGeneration++
			if lease, err := checkouts.taskCheckout(ctx, client, &stale, nil, true); !errors.Is(err, storage.ErrTaskOwnership) {
				if lease != nil {
					lease.Close()
				}
				t.Fatalf("follow-up accepted stale conversation generation: %v", err)
			}
			stale = *saved
			stale.NativeSessionID = "other-native-session"
			if lease, err := checkouts.taskCheckout(ctx, client, &stale, nil, true); !errors.Is(err, storage.ErrTaskOwnership) {
				if lease != nil {
					lease.Close()
				}
				t.Fatalf("follow-up accepted different native session: %v", err)
			}
			attempt := *saved
			lease, err := checkouts.taskCheckout(ctx, client, &attempt, nil, true)
			if err != nil {
				t.Fatalf("follow-up cannot reopen task checkout: %v", err)
			}
			if lease != nil {
				defer lease.Close()
			}
			if lease == nil || filepath.Base(attempt.Directory) != task.ID {
				t.Fatalf("follow-up used main checkout: %+v", attempt)
			}
			if body, err := os.ReadFile(filepath.Join(attempt.Directory, "pending-work")); err != nil || string(body) != "same task pending work\n" {
				t.Fatalf("follow-up changed pending work: %q %v", body, err)
			}
			if other, err := worktrees.New(attempt.Directory).LockCheckout(); err == nil {
				_ = other.Close()
				t.Fatal("follow-up did not retain checkout lease")
			}
			detail, err := client.Task(ctx, pool.Project, task.ID)
			if err != nil || detail.Status != status {
				t.Fatalf("follow-up changed task workflow: %+v, %v", detail, err)
			}
		})
	}
}

func TestDelegationInspectionDoesNotRequireSenderWorktree(t *testing.T) {
	remote, local, client, host, pool, slot := poolRegistrationFixture(t, t.Context(), "github.com/example/native-pool", false, http.DefaultTransport)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	defer remote.Close()
	defer local.Close()
	defer host.Close()
	defer host.Config.Handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	if err := remote.InsertProject(ctx, storage.Project{Ident: "receiver", ChannelName: "receiver", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	parent, err := remote.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: "Operations parent", Reporter: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := remote.UpdateTaskWorkflow(ctx, pool.Project, parent.ID, storage.TaskWorkflowUpdate{
		Status: "done", Changeset: json.RawMessage("null"), Policy: storage.TaskTransitionPolicy{HumanRequest: true},
	}, nil); err != nil {
		t.Fatal(err)
	}
	delegated, err := remote.DelegateTask(ctx, storage.TaskDelegationInput{
		SourceProject: pool.Project, TargetProject: "receiver", Title: "Inspect", Reporter: "test", ParentID: &parent.ID,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := remote.UpdateTaskWorkflow(ctx, "receiver", delegated.TargetTask.ID, storage.TaskWorkflowUpdate{
		Status: "done", Changeset: json.RawMessage("null"), Policy: storage.TaskTransitionPolicy{HumanRequest: true},
	}, nil); err != nil {
		t.Fatal(err)
	}
	id := delegated.SourceTask.ID
	if _, err := remote.TransitionTask(ctx, pool.Project, id, "in_progress", &slot.Owner); err != nil {
		t.Fatal(err)
	}
	reason := "parent task " + parent.ID + " has no published checkout branch"
	if err := remote.SetTaskCheckoutBlock(ctx, pool.Project, id, slot.Owner, reason); err != nil {
		t.Fatal(err)
	}
	question, err := remote.AskTaskQuestion(ctx, pool.Project, id, storage.CheckoutBlockQuestion(reason), nil, &slot.Owner)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := remote.AnswerTaskQuestion(ctx, pool.Project, id, question.ID, "Inspect the completed delegation")
	if err != nil {
		t.Fatal(err)
	}
	if lease, err := (taskCheckoutOps{}).reserveLargeCheckout(ctx, client, pool.Project, pool.Directory, id, slot.Owner); err != nil || lease != nil {
		t.Fatalf("inspection tried to reserve a checkout: lease=%v err=%v", lease, err)
	}
	run := storage.WorkerRun{Project: pool.Project, Owner: slot.Owner, Directory: pool.Directory}
	if lease, err := (taskCheckoutOps{}).waitForTaskCheckout(ctx, client, &run, id, nil, false); err != nil || lease != nil || run.Directory != pool.Directory {
		t.Fatalf("inspection tried to provision a checkout: dir=%s lease=%v err=%v", run.Directory, lease, err)
	}
	source, err := client.TaskDetail(ctx, pool.Project, id)
	if err != nil || source.Task.WaitingOnUser || source.Task.CheckoutBlock != nil || source.Task.Status != "in_progress" {
		t.Fatalf("sender should be ready for inspection: %+v, %v", source, err)
	}
	foundAnswer := false
	for _, comment := range source.Comments {
		if comment.ID == answer.ID {
			foundAnswer = true
			break
		}
	}
	if !foundAnswer {
		t.Fatal("user answer is missing from the task available to the inspecting worker")
	}
	completed, err := remote.UpdateTaskWorkflow(ctx, pool.Project, id, storage.TaskWorkflowUpdate{
		Status: "done", Changeset: json.RawMessage("null"),
	}, &slot.Owner)
	if err != nil || completed.Status != "done" {
		t.Fatalf("inspected sender could not complete: %+v, %v", completed, err)
	}
	target, err := client.Task(ctx, "receiver", delegated.TargetTask.ID)
	if err != nil || target.Status != "done" {
		t.Fatalf("inspection changed receiver completion: %+v, %v", target, err)
	}
}

func TestLargeCheckoutObservationAppliesToOtherHostAndTask(t *testing.T) {
	realGit := os.Getenv("AMUX_INTEGRATION") == "1"
	// This fixture starts many Git processes; Windows CI can spend most of a
	// short deadline creating the two repositories under package-level load.
	remote, local, client, host, pool, slot := poolRegistrationFixture(t, t.Context(), "github.com/example/native-pool", realGit, http.DefaultTransport)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	defer remote.Close()
	defer local.Close()
	defer host.Close()
	defer host.Config.Handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())

	working := pool.Directory
	var small string
	var checkouts taskCheckoutOps
	if !realGit {
		// Provisioning reports the resolved path, which differs from the
		// temporary directory name on macOS and Windows.
		canonical, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		small = canonical
		fixture := newWorkerCheckoutFixture(t, nil, map[string]bool{working: true, small: false})
		checkouts = fixture.ops()
	} else {
		origin := t.TempDir()

		runGit(t, origin, "init", "--bare", "--initial-branch=main")
		runGit(t, working, "symbolic-ref", "HEAD", "refs/heads/main")
		runGit(t, working, "config", "url."+filepath.ToSlash(origin)+".insteadOf", "git@github.com:example/native-pool.git")
		runGit(t, working, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "initial commit")
		runGit(t, working, "push", "origin", "main")
		small = filepath.Join(t.TempDir(), "second-host")
		runGit(t, filepath.Dir(small), "clone", origin, small)
		canonical, err := filepath.EvalSymlinks(small)
		if err != nil {
			t.Fatal(err)
		}
		small = canonical
		runGit(t, small, "config", "url."+filepath.ToSlash(origin)+".insteadOf", "git@github.com:example/native-pool.git")
		runGit(t, small, "remote", "set-url", "origin", "git@github.com:example/native-pool.git")
		// A shared repository may contain unpublished work when an agent starts.
		runGit(t, small, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "unpublished work")
	}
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
	if realGit {
		lfs := t.TempDir()
		runGit(t, working, "config", "lfs.storage", lfs)
		object, err := os.Create(filepath.Join(lfs, "git-lfs-data"))
		if err != nil {
			t.Fatal(err)
		}
		if err := object.Truncate(worktrees.DefaultMaxRepositoryBytes + 1); err != nil {
			t.Fatal(err)
		}
		if err := object.Close(); err != nil {
			t.Fatal(err)
		}

	}
	first, err := remote.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: "first host", Reporter: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	firstLease, err := checkouts.reserveLargeCheckout(ctx, client, pool.Project, working, first.ID, slot.Owner)
	if err != nil || firstLease == nil {
		t.Fatalf("large host did not reserve its default checkout: %v, %v", firstLease, err)
	}
	defer firstLease.Close()
	second, err := remote.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: "second host", Reporter: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if secondLease, err := checkouts.reserveLargeCheckout(ctx, client, pool.Project, working, second.ID, slot.Owner); err == nil || secondLease != nil {
		t.Fatalf("second task obtained the busy checkout: %v, %v", secondLease, err)
	}
	if above, err := checkouts.openRepository(small).RepositoryExceedsLimit(ctx, worktrees.DefaultMaxRepositoryBytes); err != nil || above {
		t.Fatalf("second host fixture is not a small clone: %v, %v", above, err)
	}
	secondLease, err := checkouts.reserveLargeCheckout(ctx, client, pool.Project, small, second.ID, slot.Owner)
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
	lease, err := checkouts.provisionTaskCheckout(ctx, client, &run, project, task, secondLease, false)
	if err != nil || lease != nil || !run.LargeRepository || run.Directory != small {
		t.Fatalf("second host did not provision on default: run=%+v lease=%v err=%v", run, lease, err)
	}
	if realGit {
		runGit(t, small, "merge-base", "--is-ancestor", "origin/main", "HEAD^")
	}
	binding, err := remote.TaskCheckoutBinding(ctx, pool.Project, second.ID)
	if err != nil || binding == nil || !binding.LargeRepository || binding.Branch != "main" || !binding.Published {
		t.Fatalf("second task has the wrong branch binding: %+v, %v", binding, err)
	}
	priorTask, err := client.Task(ctx, pool.Project, prior.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := secondLease.Close(); err != nil {
		t.Fatal(err)
	}
	if realGit {
		linked := filepath.Join(t.TempDir(), "previous-task-checkout")
		runGit(t, small, "worktree", "add", "-b", priorBinding.Branch, linked)
		run.Directory = linked
	}
	lease, err = checkouts.provisionTaskCheckout(ctx, client, &run, project, priorTask, nil, false)
	if err != nil || lease == nil || run.Directory != small {
		t.Fatalf("existing task did not start in the shared repository: directory=%q lease=%v err=%v", run.Directory, lease, err)
	}
	defer lease.Close()
	recorded, err := remote.TaskCheckoutBinding(ctx, pool.Project, prior.ID)
	priorBinding.Branch, priorBinding.Prefix, priorBinding.LargeRepository = "main", "", true
	priorBinding.BaseBranch, priorBinding.IntegrationTarget = "main", "main"
	if err != nil || recorded == nil || *recorded != priorBinding {
		t.Fatalf("shared repository binding\n Recv: %+v, %v\n Want %+v", recorded, err, priorBinding)
	}
}

func TestCompletedParentFollowupChecksOutAndCompletes(t *testing.T) {
	ctx := t.Context()
	realGit := os.Getenv("AMUX_INTEGRATION") == "1"
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	store, local, client, gateway, pool, slot := poolRegistrationFixture(t, ctx, "github.com/example/native-pool", realGit, http.DefaultTransport)
	defer store.Close()
	defer local.Close()
	defer gateway.Close()
	defer gateway.Config.Handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(ctx)
	if err := store.SetPluginEnabled(ctx, "review", false); err != nil {
		t.Fatal(err)
	}
	origin := t.TempDir()
	root := pool.Directory
	var checkouts taskCheckoutOps
	var fixture *workerCheckoutFixture
	if !realGit {
		fixture = newWorkerCheckoutFixture(t, nil, map[string]bool{root: false})
		checkouts = fixture.ops()
	} else {
		runGit(t, origin, "init", "--bare", "--initial-branch=main")
		runGit(t, root, "symbolic-ref", "HEAD", "refs/heads/main")
		runGit(t, root, "config", "url."+filepath.ToSlash(origin)+".insteadOf", "git@github.com:example/native-pool.git")
		runGit(t, root, "config", "user.name", "Fixture")
		runGit(t, root, "config", "user.email", "fixture@example.test")
		runGit(t, root, "commit", "--allow-empty", "-m", "Initial")
		runGit(t, root, "push", "-u", "origin", "main")
	}
	parent, err := store.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: "Landed parent", Reporter: "fixture"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.TransitionTask(ctx, pool.Project, parent.ID, "in_progress", &slot.Owner); err != nil {
		t.Fatal(err)
	}
	child, err := store.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: "Follow up", Reporter: "fixture", ParentID: &parent.ID}, nil)
	if err != nil {
		t.Fatal(err)
	}
	child, err = store.TransitionTask(ctx, pool.Project, child.ID, "in_progress", &slot.Owner)
	if err != nil {
		t.Fatal(err)
	}
	run := storage.WorkerRun{Project: pool.Project, Directory: root, Owner: slot.Owner}
	project, err := checkoutProject(ctx, client, pool.Project)
	if err != nil || project == nil {
		t.Fatalf("read checkout project: %+v %v", project, err)
	}
	if lease, err := checkouts.provisionTaskCheckout(ctx, client, &run, project, child, nil, false); !errors.Is(err, storage.ErrTaskCheckoutPrerequisite) {
		if lease != nil {
			_ = lease.Close()
		}
		t.Fatalf("unpublished parent must reach the worker as a checkout prerequisite: %v", err)
	}
	parentBranch := "amux/" + parent.ID
	if realGit {
		runGit(t, root, "checkout", "-b", parentBranch)
		runGit(t, root, "commit", "--allow-empty", "-m", "Parent work")
		runGit(t, root, "push", "origin", parentBranch)
		runGit(t, root, "checkout", "main")
		runGit(t, root, "merge", "--ff-only", parentBranch)
		runGit(t, root, "push", "origin", "main")
	}
	head := func(dir, ref string) string {
		t.Helper()
		output, err := exec.Command("git", "-C", dir, "rev-parse", "--verify", ref).Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(output))
	}
	landed := strings.Repeat("a", 40)
	if realGit {
		landed = head(root, "HEAD")
	}
	if _, err := store.AddTaskComment(ctx, pool.Project, parent.ID, "fixture", "agent", "Work completed: "+landed, nil, &slot.Owner); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateTaskWorkflow(ctx, pool.Project, parent.ID, storage.TaskWorkflowUpdate{Status: "done", Policy: storage.TaskTransitionPolicy{HumanRequest: true}}, nil); err != nil {
		t.Fatal(err)
	}
	var latest string
	if realGit {
		runGit(t, root, "push", "origin", "--delete", parentBranch)
		runGit(t, root, "branch", "-d", parentBranch)
		runGit(t, root, "commit", "--allow-empty", "-m", "Later upstream change")
		runGit(t, root, "push", "origin", "main")
		latest = head(root, "HEAD")
	}
	dirty := filepath.Join(root, "other-owner.txt")
	if err := os.WriteFile(dirty, []byte("unpublished"), 0600); err != nil {
		t.Fatal(err)
	}
	reason := "parent task " + parent.ID + " has no published checkout branch"
	if err := client.SetTaskCheckoutBlock(ctx, pool.Project, child.ID, slot.Owner, reason); err != nil {
		t.Fatal(err)
	}
	if _, err := client.AskTaskQuestion(ctx, pool.Project, child.ID, storage.CheckoutBlockQuestion(reason), nil, &slot.Owner); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer func() { cancel() }()
	lease, err := checkouts.waitForTaskCheckout(ctx, client, &run, child.ID, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.Close(); err != nil {
		t.Fatal(err)
	}
	questions, err := client.OpenTaskQuestions(ctx)
	if err != nil || len(questions) != 0 {
		t.Fatalf("recovered checkout still has open questions: %+v %v", questions, err)
	}
	if filepath.Base(run.Directory) != child.ID || (realGit && head(run.Directory, "HEAD") != latest) {
		t.Fatal("worker did not start the follow-up in its own checkout of the landed work")
	}
	t.Run("fresh host uses the recorded branch and target", func(t *testing.T) {
		otherHome := t.TempDir()
		t.Setenv("HOME", otherHome)
		t.Setenv("USERPROFILE", otherHome)
		clone := filepath.Join(otherHome, "project")
		otherCheckouts := checkouts
		if !realGit {
			clone = t.TempDir()
			otherCheckouts = newWorkerCheckoutFixture(t, nil, map[string]bool{clone: false}).ops()
		} else {
			runGit(t, otherHome, "clone", origin, clone)
			runGit(t, clone, "remote", "set-url", "origin", "git@github.com:example/native-pool.git")
			runGit(t, clone, "config", "url."+filepath.ToSlash(origin)+".insteadOf", "git@github.com:example/native-pool.git")
		}
		phaseCtx, phaseCancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer phaseCancel()
		second := storage.WorkerRun{Project: pool.Project, Directory: clone, Owner: slot.Owner}
		secondLease, err := otherCheckouts.waitForTaskCheckout(phaseCtx, client, &second, child.ID, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		defer secondLease.Close()
		binding, err := client.TaskCheckoutBinding(phaseCtx, pool.Project, child.ID)
		if err != nil || binding == nil || binding.BaseBranch != "main" || binding.IntegrationTarget != "main" ||
			binding.RequiredCommit != landed || binding.Branch != "amux/"+child.ID {
			t.Fatalf("unexpected recovered binding: %+v, %v", binding, err)
		}
		if second.Directory == run.Directory || (realGit && head(second.Directory, "HEAD") != latest) {
			t.Fatal("fresh checkout did not reopen the published task branch")
		}
	})
	if realGit {
		cancel()
		ctx, cancel = context.WithTimeout(t.Context(), 30*time.Second)
		if err := os.WriteFile(filepath.Join(run.Directory, "followup.txt"), []byte("follow-up\n"), 0600); err != nil {
			t.Fatal(err)
		}
		runGit(t, run.Directory, "add", "followup.txt")
		runGit(t, run.Directory, "commit", "-m", "Complete follow-up")
		runGit(t, run.Directory, "push", "origin", "HEAD:refs/heads/amux/"+child.ID, "HEAD:refs/heads/main")
		completed := head(run.Directory, "HEAD")
		finished, err := store.CompleteTaskWork(ctx, pool.Project, child.ID, completed, &slot.Owner)
		if err != nil || finished.Status != "done" {
			t.Fatalf("follow-up did not complete with its pushed commit: %+v %v", finished, err)
		}
		if head(origin, "refs/heads/main") != completed || head(root, "HEAD") != latest {
			t.Fatal("follow-up did not advance the remote independently of the shared checkout")
		}
	}
	if data, err := os.ReadFile(dirty); err != nil || string(data) != "unpublished" {
		t.Fatalf("shared checkout changes were disturbed: %q %v", data, err)
	}
	cancel()
	ctx, cancel = context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	// A historical review of the same parent must see the completed revision,
	// even after both the unrelated upstream change and the follow-up landed.
	review, err := store.InsertTask(ctx, storage.TaskInsert{Project: pool.Project, Title: "Review landed work", Reporter: "fixture", ParentID: &parent.ID, Labels: []string{"task-review"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	reviewer := slot.Owner
	reviewer.SessionID = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	reviewer.InstanceID = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
	if _, err := store.TransitionTask(ctx, pool.Project, review.ID, "in_progress", &reviewer); err != nil {
		t.Fatal(err)
	}
	reviewRun := storage.WorkerRun{Project: pool.Project, Directory: root, Owner: reviewer}
	reviewLease, err := checkouts.waitForTaskCheckout(ctx, client, &reviewRun, review.ID, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	defer reviewLease.Close()
	if !realGit {
		path, err := projectid.CanonicalDirectory(reviewRun.Directory)
		if err != nil {
			t.Fatal(err)
		}
		request := fixture.managed[path]
		if request.Branch != "amux/"+review.ID || !request.ExactBase || !request.DeferPublication || request.BaseCommit != landed ||
			request.RecoveryCommit != landed || request.BaseFallback != "main" {
			t.Fatalf("review did not pin the landed parent commit: %+v", request)
		}
		return
	}
	if got := head(reviewRun.Directory, "HEAD"); got != landed {
		t.Fatalf("review started at %s, want exact parent commit %s", got, landed)
	}
}

type contextPromptSession struct {
	waitingPresenceSession
	prompts chan string
	sink    conversation.Sink
}

func (s *contextPromptSession) Prompt(ctx context.Context, text string) (string, error) {
	select {
	case s.prompts <- text:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	err := s.sink(ctx, conversation.Event{Kind: "turn_completed", SessionID: "context-native", Status: "end_turn"})
	return "end_turn", err
}

func TestWorkerPromptContextUsesTaskWorktree(t *testing.T) {
	testWorkerPromptContextUsesTaskWorktree(t, false)
}

func TestMissingThreadRecoveryUsesTaskWorktree(t *testing.T) {
	testWorkerPromptContextUsesTaskWorktree(t, true)
}

func testWorkerPromptContextUsesTaskWorktree(t *testing.T, recoverMissing bool) {
	setup := t.Context()
	realGit := os.Getenv("AMUX_INTEGRATION") == "1"
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	remote, local, client, host, pool, slot := poolRegistrationFixture(t, setup, "github.com/example/native-pool", realGit, http.DefaultTransport)
	defer remote.Close()
	defer local.Close()
	defer host.Close()
	defer host.Config.Handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	var checkouts taskCheckoutOps
	// Capture the real worktree's Git metadata before the prompt. Process
	// startup on Windows can consume the two-second prompt context budget.
	promptGit := newWorkerCheckoutFixture(t, map[string]string{"fixture.txt": "fixture\n"}, map[string]bool{pool.Directory: false})
	promptCheckout := tools.CheckoutTools{Git: promptGit}
	isManaged := realManagedCheckout
	if !realGit {
		checkouts, isManaged = promptGit.ops(), promptGit.isManaged
	} else {
		origin := t.TempDir()
		runGit(t, origin, "init", "--bare", "--initial-branch=main")
		runGit(t, pool.Directory, "symbolic-ref", "HEAD", "refs/heads/main")
		ssh := filepath.Join(home, "fixture-ssh")
		quote := func(path string) string {
			return "'" + strings.ReplaceAll(filepath.ToSlash(path), "'", "'\"'\"'") + "'"
		}
		script := fmt.Sprintf("#!/bin/sh\nfor arg do command=$arg; done\ncase \"$command\" in\n  git-upload-pack*) exec git-upload-pack %s ;;\n  git-receive-pack*) exec git-receive-pack %s ;;\n  *) exit 1 ;;\nesac\n", quote(origin), quote(origin))
		if err := os.WriteFile(ssh, []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
		runGit(t, pool.Directory, "config", "core.sshCommand", quote(ssh))
		if err := os.WriteFile(filepath.Join(pool.Directory, "fixture.txt"), []byte("fixture\n"), 0600); err != nil {
			t.Fatal(err)
		}
		runGit(t, pool.Directory, "add", "fixture.txt")
		runGit(t, pool.Directory, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "initial commit")
		runGit(t, pool.Directory, "push", "origin", "main")
	}
	task, err := remote.InsertTask(setup, storage.TaskInsert{Project: pool.Project, Title: "task context", Reporter: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = remote.TransitionTask(setup, pool.Project, task.ID, "in_progress", &slot.Owner); err != nil {
		t.Fatal(err)
	}
	thread, err := remote.CreateConversation(setup, pool.Project, task.ID, &slot.Owner)
	if err != nil {
		t.Fatal(err)
	}
	run := storage.WorkerRun{ID: uuid.NewString(), Server: host.URL, Project: pool.Project, ConversationID: thread.ID, Directory: pool.Directory, Owner: slot.Owner}
	if err := local.SaveWorkerRun(setup, run); err != nil {
		t.Fatal(err)
	}
	if recoverMissing {
		if _, err := local.QueueWorkerEvent(setup, run.ID, conversation.Event{Kind: "session_ready", SessionID: "old-native"}); err != nil {
			t.Fatal(err)
		}
		if err := Flush(setup, local, client, run.ID); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(setup, 30*time.Second)
	defer cancel()
	workerCtx, stop := context.WithCancel(ctx)
	defer stop()
	prompts := make(chan string, 1)
	done := make(chan error, 1)
	const marker = "TASK_WORKTREE_CONTEXT_MARKER"
	go func() {
		done <- Run(workerCtx, Config{Store: local, Client: client, RunID: run.ID, taskCheckouts: checkouts, promptCheckout: promptCheckout, Open: func(openCtx context.Context, actual storage.WorkerRun, sink conversation.Sink) (providers.Session, error) {
			if actual.Directory == pool.Directory || !isManaged(openCtx, actual.Directory) {
				return nil, fmt.Errorf("provider did not open task worktree: %s", actual.Directory)
			}
			if recoverMissing && actual.NativeSessionID == "old-native" {
				return nil, codex.ErrMissingThread
			}
			if realGit {
				checkout, err := projectid.ResolveCheckout(openCtx, actual.Directory)
				if err != nil {
					return nil, err
				}
				revision, err := projectid.ObserveGit(openCtx, checkout.Directory, "rev-parse", "HEAD")
				if err != nil {
					return nil, err
				}
				promptGit.sources[checkout.Directory] = false
				promptGit.revision = revision
			}
			dir := filepath.Join(actual.Directory, ".agents", "knowledge")
			if err := os.MkdirAll(dir, 0700); err != nil {
				return nil, err
			}
			doc := "---\nokf_version: \"0.2\"\ntype: Guide\ntitle: Checkout integrity\nstatus: stable\n---\n# Checkout integrity\n\nCheckout integrity token: " + marker + "\n"
			if err := os.WriteFile(filepath.Join(dir, "guide.md"), []byte(doc), 0600); err != nil {
				return nil, err
			}
			if _, err := promptCheckout.Index(openCtx, client, pool.Project, actual.Directory); err != nil {
				return nil, err
			}
			if err := sink(openCtx, conversation.Event{Kind: "session_ready", SessionID: "context-native"}); err != nil {
				return nil, err
			}
			return &contextPromptSession{waitingPresenceSession: waitingPresenceSession{done: make(chan struct{})}, prompts: prompts, sink: sink}, nil
		}})
	}()
	command := uuid.NewString()
	if err := client.Enqueue(ctx, pool.Project, thread.ID, command, conversation.Command{Kind: "prompt", Text: "checkout integrity"}); err != nil {
		t.Fatal(err)
	}
	select {
	case text := <-prompts:
		if !strings.Contains(text, marker) {
			t.Fatalf("task worktree context missing from prompt: %q", text)
		}
	case err := <-done:
		t.Fatalf("worker stopped before prompt: %v", err)
	case <-ctx.Done():
		t.Fatal("provider did not receive prompt")
	}
	saved, err := local.WorkerRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved == nil || saved.Directory != pool.Directory {
		t.Fatalf("saved recovery run = %+v, want directory %q", saved, pool.Directory)
	}
	waitLifecycle(t, ctx, func() bool {
		events, err := client.ConversationEvents(ctx, pool.Project, thread.ID, 0, 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range events {
			if e.Event.Kind != "user_message" || e.Event.MessageID != command {
				continue
			}
			var data struct {
				Receipt struct {
					Knowledge []string `json:"knowledge"`
				} `json:"amux_prompt_context"`
			}
			if err := json.Unmarshal(e.Event.Data, &data); err != nil {
				t.Fatal(err)
			}
			want := "okf://github.com/example/native-pool.git/.agents/knowledge/guide.md"
			if len(data.Receipt.Knowledge) != 1 || data.Receipt.Knowledge[0] != want {
				t.Fatalf("knowledge receipt = %v, want %s once", data.Receipt.Knowledge, want)
			}
			return true
		}
		return false
	})
	stop()
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("worker did not stop")
	}
}

func TestWorkerPromptContinuesWhenPatternLookupTimesOut(t *testing.T) {
	canceled := make(chan struct{})
	_, local, client, run, _ := lifecycleGatewayFixture(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/v1/patterns":
				<-r.Context().Done()
				close(canceled)
			case strings.HasSuffix(r.URL.Path, "/memories/search"):
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"project_ident":"demo","model_identity":"fixture","results":[]}`)
			default:
				next.ServeHTTP(w, r)
			}
		})
	})
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	prompts := make(chan string, 1)
	workerCtx, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 1)
	go func() {
		done <- Run(workerCtx, Config{Store: local, Client: client, RunID: run.ID, Open: func(openCtx context.Context, _ storage.WorkerRun, sink conversation.Sink) (providers.Session, error) {
			if err := sink(openCtx, conversation.Event{Kind: "session_ready", SessionID: "context-native"}); err != nil {
				return nil, err
			}
			return &contextPromptSession{waitingPresenceSession: waitingPresenceSession{done: make(chan struct{})}, prompts: prompts, sink: sink}, nil
		}})
	}()
	if err := client.Enqueue(ctx, run.Project, run.ConversationID, uuid.NewString(), conversation.Command{Kind: "prompt", Text: "checkout"}); err != nil {
		t.Fatal(err)
	}
	select {
	case text := <-prompts:
		if text != "checkout" {
			t.Fatalf("optional context changed user input: %q", text)
		}
	case <-ctx.Done():
		t.Fatal("optional context prevented prompt delivery")
	}
	select {
	case <-canceled:
	case <-ctx.Done():
		t.Fatal("optional request was not canceled")
	}
	stop()
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("worker did not stop")
	}
}

func TestWorkerPromptContextSurvivesJournalReopen(t *testing.T) {
	remote, local, client, run, thread := lifecycleGatewayFixture(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/memories/search") {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"project_ident":"demo","model_identity":"fixture","results":[]}`)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	setup := t.Context()
	slot := 0
	if _, err := remote.RegisterTarget(auth.WithEnrolledMachine(setup, uuid.NewString()), run.Project,
		storage.TargetRegistration{Origin: run.Owner, Generation: run.Owner.InstanceID, Slot: &slot}, time.Now()); err != nil {
		t.Fatal(err)
	}
	summary := "Keep local changes when switching a checkout."
	pattern, err := remote.InsertPattern(setup, storage.PatternInsert{Title: "checkout", Summary: &summary, Body: summary, State: "active", Version: "latest", Author: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(setup, 30*time.Second)
	defer cancel()
	prompts := make(chan string, 3)
	start := func(store *storage.Store) (context.CancelFunc, <-chan error) {
		workerCtx, stop := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() {
			done <- Run(workerCtx, Config{Store: store, Client: client, RunID: run.ID, Open: func(openCtx context.Context, _ storage.WorkerRun, sink conversation.Sink) (providers.Session, error) {
				if err := sink(openCtx, conversation.Event{Kind: "session_ready", SessionID: "context-native"}); err != nil {
					return nil, err
				}
				return &contextPromptSession{waitingPresenceSession: waitingPresenceSession{done: make(chan struct{})}, prompts: prompts, sink: sink}, nil
			}})
		}()
		return stop, done
	}
	finish := func(stop context.CancelFunc, done <-chan error) {
		stop()
		select {
		case err := <-done:
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal("worker did not stop")
		}
	}
	send := func() string {
		id := uuid.NewString()
		if err := client.Enqueue(ctx, run.Project, thread.ID, id, conversation.Command{Kind: "prompt", Text: "checkout"}); err != nil {
			t.Fatal(err)
		}
		var text string
		select {
		case text = <-prompts:
		case <-ctx.Done():
			t.Fatal("provider did not receive prompt")
		}
		waitLifecycle(t, ctx, func() bool {
			commands, err := remote.ConversationCommands(ctx, run.Project, thread.ID, 0, 100)
			if err != nil {
				t.Fatal(err)
			}
			for _, command := range commands {
				if command.ID == id && command.State == "done" {
					return true
				}
			}
			return false
		})
		return text
	}
	stop, done := start(local)
	t.Cleanup(stop)
	if text := send(); !strings.Contains(text, summary) || !strings.Contains(text, pattern.ID) {
		t.Fatalf("first provider prompt lacks pattern context: %q", text)
	}
	if text := send(); text != "checkout" {
		t.Fatalf("same worker repeated context: %q", text)
	}
	finish(stop, done)
	saved, err := local.WorkerRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := local.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := storage.Open(ctx, saved.JournalPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reopened.Close() })
	stop, done = start(reopened)
	t.Cleanup(stop)
	if text := send(); text != "checkout" {
		t.Fatalf("resumed worker repeated context: %q", text)
	}
	finish(stop, done)
	events, err := client.ConversationEvents(ctx, run.Project, thread.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	users, receipts := 0, 0
	for _, event := range events {
		if event.Event.Kind != "user_message" {
			continue
		}
		users++
		if event.Event.Text != "checkout" {
			t.Fatalf("context replaced original user input: %q", event.Event.Text)
		}
		if strings.Contains(string(event.Event.Data), "amux_prompt_context") {
			receipts++
			if strings.Contains(string(event.Event.Data), summary) || event.Author == nil {
				t.Fatalf("invalid context receipt: %+v", event)
			}
		}
	}
	if users != 3 || receipts != 1 {
		t.Fatalf("user messages=%d context receipts=%d", users, receipts)
	}
}

func TestWorkerPromptRecordsFailedMemoryRecall(t *testing.T) {
	_, local, client, run, thread := lifecycleGatewayFixture(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/memories/search") {
				http.Error(w, `{"error":"inference unavailable"}`, http.StatusServiceUnavailable)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	prompts := make(chan string, 1)
	workerCtx, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 1)
	go func() {
		done <- Run(workerCtx, Config{Store: local, Client: client, RunID: run.ID, Open: func(openCtx context.Context, _ storage.WorkerRun, sink conversation.Sink) (providers.Session, error) {
			if err := sink(openCtx, conversation.Event{Kind: "session_ready", SessionID: "context-native"}); err != nil {
				return nil, err
			}
			return &contextPromptSession{waitingPresenceSession: waitingPresenceSession{done: make(chan struct{})}, prompts: prompts, sink: sink}, nil
		}})
	}()
	if err := client.Enqueue(ctx, run.Project, run.ConversationID, uuid.NewString(), conversation.Command{Kind: "prompt", Text: "checkout"}); err != nil {
		t.Fatal(err)
	}
	select {
	case text := <-prompts:
		if text != "checkout" {
			t.Fatalf("failed recall changed user input: %q", text)
		}
	case <-ctx.Done():
		t.Fatal("failed recall prevented prompt delivery")
	}
	waitLifecycle(t, ctx, func() bool {
		events, err := client.ConversationEvents(ctx, run.Project, thread.ID, 0, 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range events {
			if e.Event.Kind == "state" && e.Event.Status == "memory_recall_failed" {
				if !strings.HasPrefix(e.Event.Text, "This turn ran without memory: memory recall failed") {
					t.Fatalf("recall failure text = %q", e.Event.Text)
				}
				return true
			}
		}
		return false
	})
	stop()
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("worker did not stop")
	}
}
