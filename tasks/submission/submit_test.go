package submission

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/auth"
	server "github.com/nitecon/amux/gateway"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/identity/agent"
)

func TestSubmissionGoalScopeAllowsUntaggedTaskAndRequiresTaggedMatch(t *testing.T) {
	release := "release"
	other := "other"
	for _, test := range []struct {
		name     string
		selected *string
		task     *string
		want     bool
	}{
		{"selected goal may submit untagged task", &release, nil, true},
		{"unscoped task", nil, nil, true},
		{"tagged task requires a selected goal", nil, &release, false},
		{"tagged task requires matching goal", &other, &release, false},
		{"matching tagged task", &release, &release, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := submissionGoalMatches(test.selected, test.task); got != test.want {
				t.Fatalf("submissionGoalMatches = %v, want %v", got, test.want)
			}
		})
	}
}

func TestSubmitWorkPathsRequireOneBoundedJSONArray(t *testing.T) {
	for _, contents := range []string{`["main.go"] ["extra.go"]`, `["main.go"] trailing`, `null`, `{}`, `["main.go", null]`} {
		path := filepath.Join(t.TempDir(), "paths.json")
		if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := readSubmitWorkPaths(path); err == nil {
			t.Fatalf("accepted invalid path-list document %q", contents)
		}
	}

	path := filepath.Join(t.TempDir(), "paths.json")
	if err := os.WriteFile(path, []byte("[\"main.go\"]  \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	paths, err := readSubmitWorkPaths(path)
	if err != nil || len(paths) != 1 || paths[0] != "main.go" {
		t.Fatalf("valid single JSON array was rejected: %#v %v", paths, err)
	}
	if err := os.WriteFile(path, []byte(`[" main.go ","","-dash.go"]`), 0o600); err != nil {
		t.Fatal(err)
	}
	paths, err = readSubmitWorkPaths(path)
	if err != nil || !reflect.DeepEqual(paths, []string{" main.go ", "", "-dash.go"}) {
		t.Fatalf("path manifest did not preserve literal string elements: %#v %v", paths, err)
	}
	if err := os.WriteFile(path, []byte(`["`+strings.Repeat("x", maxSubmitWorkPathsBytes)+`"]`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readSubmitWorkPaths(path); err == nil || !strings.Contains(err.Error(), "4 MiB") {
		t.Fatalf("oversized path-list document was not bounded: %v", err)
	}
}

func TestSubmissionRootKeepsExplicitRepositorySubdirectory(t *testing.T) {
	repo := t.TempDir()
	gitFixture(t, repo, "remote", "https://github.com/team/repo.git")
	requested := filepath.Join(repo, "nested", "checkout")
	if err := os.MkdirAll(requested, 0o700); err != nil {
		t.Fatal(err)
	}
	requested, err := filepath.EvalSymlinks(requested)
	if err != nil {
		t.Fatal(err)
	}
	repo, err = filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	root, identity, err := canonicalSubmissionRoot(context.Background(), requested, projectid.Resolve)
	if err != nil {
		t.Fatal(err)
	}
	if root != requested || identity.Directory != repo {
		t.Fatalf("explicit request root=%q, repository identity root=%q; want %q and %q", root, identity.Directory, requested, repo)
	}
}

func TestAdhocProjectAcceptsLocalBareCheckoutRemote(t *testing.T) {
	repo := t.TempDir()
	gitFixture(t, repo, "remote", filepath.Join(t.TempDir(), "local-bare.git"))
	_, identity, err := canonicalSubmissionRoot(context.Background(), repo, projectid.Resolve)
	if err != nil {
		t.Fatal(err)
	}
	adhoc := storage.ProjectOverview{Project: storage.Project{Ident: "adhoc", Kind: "adhoc"}}
	if !CheckoutMatchesProject(adhoc, identity) {
		t.Fatalf("local bare checkout was rejected for an unbound ad-hoc project: %+v", identity)
	}
	if CheckoutMatchesProject(adhoc, projectid.Identity{Upstream: "github.com/team/repo"}) {
		t.Fatal("ad-hoc project accepted a supported upstream even though target registration requires no remote binding")
	}
	repository := storage.ProjectOverview{Project: storage.Project{Ident: "repo", Kind: "repo"}}
	if CheckoutMatchesProject(repository, identity) {
		t.Fatal("checkout with no canonical repository identity matched an unbound repository project")
	}
}

func TestWorkSubmissionOwnerPreflightRunsBeforePathFileRead(t *testing.T) {
	ctx := context.Background()
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "preflight.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	remote := "github.com/team/demo"
	if err := store.InsertProject(ctx, storage.Project{Ident: "demo", ChannelName: "demo", Kind: "repo", CanonicalRemote: &remote}); err != nil {
		t.Fatal(err)
	}
	owner := agent.Origin{SessionID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", InstanceID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", Provider: "codex", OS: "linux"}
	task, err := store.InsertTask(ctx, storage.TaskInsert{Project: "demo", Title: "Owned task", Reporter: "fixture"}, &owner)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ApplyTaskTransition(ctx, "demo", task.ID, "in_progress", &owner, storage.TaskTransitionPolicy{}); err != nil {
		t.Fatal(err)
	}
	handler, err := server.NewHandler(store, "submission-test-key")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(handler)
	defer host.Close()
	client, err := gatewayclient.New(host.URL, "submission-test-key", host.Client())
	if err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	resolve := fixtureSubmissionIdentity(t, repo, remote)
	wrongOwner := owner
	wrongOwner.InstanceID = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	_, err = submitTask(ctx, client, Input{
		Project: "demo", Root: repo, TaskID: task.ID, Message: "publish", PathsFile: filepath.Join(t.TempDir(), "must-not-be-read.json"), Origin: &wrongOwner,
	}, filepath.Join(t.TempDir(), "preferences.json"), resolve)
	if err == nil || !strings.Contains(err.Error(), "exact execution") || strings.Contains(err.Error(), "must-not-be-read") {
		t.Fatalf("work submission did not reject ownership before reading paths: %v", err)
	}
	current, err := store.Task(ctx, "demo", task.ID)
	if err != nil || current.Task.Status != "in_progress" || current.Task.OwnerOrigin == nil || *current.Task.OwnerOrigin != owner {
		t.Fatalf("preflight changed the owned task: %+v %v", current, err)
	}
	invalidPreferences := filepath.Join(t.TempDir(), "invalid-preferences.json")
	if err := os.WriteFile(invalidPreferences, []byte(`{"work_submission":{"mode":null}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	missingPaths := filepath.Join(t.TempDir(), "must-not-be-read.json")
	_, err = submitTask(ctx, client, Input{
		Project: "demo", Root: repo, TaskID: task.ID, Message: "publish", PathsFile: missingPaths, Origin: &owner,
	}, invalidPreferences, resolve)
	if err == nil || !strings.Contains(err.Error(), "mode cannot be null") || strings.Contains(err.Error(), missingPaths) {
		t.Fatalf("invalid settings were not rejected before path/Git submission: %v", err)
	}
}

func TestWorkSubmissionAllowsAnotherOwnedTaskInBoundConversationProject(t *testing.T) {
	ctx := context.Background()
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "same-project-task.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	remote := "github.com/team/demo"
	if err := store.InsertProject(ctx, storage.Project{Ident: "demo", ChannelName: "demo", Kind: "repo", CanonicalRemote: &remote}); err != nil {
		t.Fatal(err)
	}
	owner := agent.Origin{SessionID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", InstanceID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", Provider: "codex", OS: "linux"}
	boundTask, err := store.InsertTask(ctx, storage.TaskInsert{Project: "demo", Title: "Conversation task", Reporter: "fixture"}, &owner)
	if err != nil {
		t.Fatal(err)
	}
	ownedTask, err := store.InsertTask(ctx, storage.TaskInsert{Project: "demo", Title: "Separate owned task", Reporter: "fixture"}, &owner)
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range []string{boundTask.ID, ownedTask.ID} {
		if _, err := store.ApplyTaskTransition(ctx, "demo", task, "in_progress", &owner, storage.TaskTransitionPolicy{}); err != nil {
			t.Fatal(err)
		}
	}
	conversation, err := store.CreateConversation(ctx, "demo", boundTask.ID, &owner)
	if err != nil {
		t.Fatal(err)
	}
	handler, err := server.NewHandler(store, "same-project-task-key")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(handler)
	defer host.Close()
	client, err := gatewayclient.New(host.URL, "same-project-task-key", host.Client())
	if err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	resolve := fixtureSubmissionIdentity(t, repo, remote)
	missingPaths := filepath.Join(t.TempDir(), "paths.json")
	_, err = submitTask(ctx, client, Input{
		Project: "demo", ConversationID: conversation.ID, Root: repo, TaskID: ownedTask.ID,
		Message: "submit owned task", PathsFile: missingPaths, Origin: &owner,
	}, filepath.Join(t.TempDir(), "preferences.json"), resolve)
	if err == nil || !strings.Contains(err.Error(), "cannot read path list") || strings.Contains(err.Error(), "bound conversation") {
		t.Fatalf("same-project owned task was rejected by the conversation's different task binding: %v", err)
	}
}

func fixtureSubmissionIdentity(t *testing.T, root, upstream string) resolveSubmissionIdentity {
	t.Helper()
	canonical, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	return func(_ context.Context, directory string) (projectid.Identity, error) {
		if directory != canonical {
			t.Fatalf("resolved checkout = %q, want %q", directory, canonical)
		}
		return projectid.Identity{Directory: canonical, Upstream: upstream}, nil
	}
}

func TestWorkSubmissionPreferencesDefaultAndPreserveExistingRootFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway-preferences.json")
	if err := os.WriteFile(path, []byte(`{"mode":"client","enrolled":{"node_id":"saved-node"},"connection":{"node_id":"existing-connection"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := LoadPreferences(path)
	if err != nil || got != DefaultPreferences() {
		t.Fatalf("missing nested work_submission did not use defaults: %+v %v", got, err)
	}
	emptyNested := filepath.Join(filepath.Dir(path), "empty-work-preferences.json")
	if err := os.WriteFile(emptyNested, []byte("{\"work_submission\":{}}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if nested, err := LoadPreferences(emptyNested); err != nil || nested != DefaultPreferences() {
		t.Fatalf("missing nested fields did not use defaults: %+v %v", nested, err)
	}
	got.Mode, got.BranchPrefix = PullRequestMode, "work/"
	if err := SavePreferences(path, got); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(data, &root); err != nil {
		t.Fatal(err)
	}
	var enrolled, connection map[string]string
	if json.Unmarshal(root["enrolled"], &enrolled) != nil || json.Unmarshal(root["connection"], &connection) != nil || string(root["mode"]) != `"client"` || enrolled["node_id"] != "saved-node" || connection["node_id"] != "existing-connection" {
		t.Fatalf("preference update removed unrelated root fields: %s", data)
	}
	loaded, err := LoadPreferences(path)
	if err != nil || loaded != got {
		t.Fatalf("saved source-compatible nested preferences = %+v, %v", loaded, err)
	}
}

func TestWorkSubmissionPreferencesRejectNullAndCorruptRootWithoutOverwrite(t *testing.T) {
	for _, contents := range []string{`{"work_submission":null}`, `{"work_submission":{"mode":null}}`, `{"work_submission":{"mode": null}}`, `{"work_submission":{"branch_prefix":null}}`, `[]`, `{bad json`} {
		path := filepath.Join(t.TempDir(), "settings.json")
		if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadPreferences(path); err == nil {
			t.Fatalf("accepted corrupt or null preference document %q", contents)
		}
		if err := SavePreferences(path, DefaultPreferences()); err == nil {
			t.Fatalf("overwrote corrupt preference document %q", contents)
		}
		data, err := os.ReadFile(path)
		if err != nil || string(data) != contents {
			t.Fatalf("corrupt document changed: %q %v", data, err)
		}
	}
	if _, err := LoadPreferences(filepath.Join(t.TempDir(), "missing.json")); err != nil {
		t.Fatalf("missing file should use defaults: %v", err)
	}
}

func TestSubmissionCommentBoundsLargePathListsAndKeepsReceiptComplete(t *testing.T) {
	ctx := context.Background()
	files := make([]string, 1400)
	for i := range files {
		files[i] = strings.Repeat("x", 80) + ".go"
	}
	outcome := &Outcome{Reference: "commit abc123", Files: files}
	comment := submissionComment(outcome)
	if len(comment) > maxTaskCommentBytes || !strings.Contains(comment, "1400 files submitted") || !strings.Contains(comment, outcome.Reference) {
		t.Fatalf("large submission comment was not bounded: len=%d text=%q", len(comment), comment)
	}
	receipt := Receipt{Reference: outcome.Reference, Files: outcome.Files}
	encoded, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Receipt
	if err := json.Unmarshal(encoded, &decoded); err != nil || len(decoded.Files) != len(files) || decoded.Files[len(files)-1] != files[len(files)-1] {
		t.Fatalf("bounded comment dropped paths from the returned receipt: files=%d err=%v", len(decoded.Files), err)
	}

	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "bounded-comment.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.InsertProject(ctx, storage.Project{Ident: "demo", ChannelName: "demo", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	origin := agent.Origin{SessionID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", InstanceID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", Provider: "codex", OS: "linux"}
	task, err := store.InsertTask(ctx, storage.TaskInsert{Project: "demo", Title: "Large submission", Reporter: "fixture"}, &origin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ApplyTaskTransition(ctx, "demo", task.ID, "in_progress", &origin, storage.TaskTransitionPolicy{}); err != nil {
		t.Fatal(err)
	}
	handler, err := server.NewHandler(store, "bounded-comment-key")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(handler)
	defer host.Close()
	client, err := gatewayclient.New(host.URL, "bounded-comment-key", host.Client())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := client.TaskComment(ctx, "demo", task.ID, comment, &origin)
	if err != nil {
		t.Fatalf("bounded agent result comment was not accepted: %v", err)
	}
	if _, err := validateSubmissionComment(raw, task.ID, comment, origin); err != nil {
		t.Fatalf("bounded agent result comment acknowledgement failed validation: %v", err)
	}
	detail, err := store.Task(ctx, "demo", task.ID)
	if err != nil || len(detail.Comments) != 1 || detail.Comments[0].Content != comment {
		t.Fatalf("bounded result comment was not committed: %+v %v", detail, err)
	}
}

func TestSubmissionRejectsCommittedWrongCommentAcknowledgement(t *testing.T) {
	ctx := context.Background()
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "wrong-ack.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.InsertProject(ctx, storage.Project{Ident: "demo", ChannelName: "demo", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	origin := agent.Origin{SessionID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", InstanceID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", Provider: "codex", OS: "linux"}
	task, err := store.InsertTask(ctx, storage.TaskInsert{Project: "demo", Title: "Owned task", Reporter: "fixture"}, &origin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ApplyTaskTransition(ctx, "demo", task.ID, "in_progress", &origin, storage.TaskTransitionPolicy{}); err != nil {
		t.Fatal(err)
	}
	handler, err := server.NewHandler(store, "wrong-ack-key")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(handler)
	defer host.Close()
	httpClient := host.Client()
	httpClient.Transport = roundTripFunc(func(request *http.Request) (*http.Response, error) {
		response, err := http.DefaultTransport.RoundTrip(request)
		if err != nil || !strings.HasSuffix(request.URL.Path, "/comments") {
			return response, err
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			return nil, err
		}
		var posted storage.TaskComment
		if err := json.Unmarshal(body, &posted); err != nil {
			return nil, err
		}
		posted.Content = "wrong acknowledged content"
		body, err = json.Marshal(posted)
		if err != nil {
			return nil, err
		}
		response.Body = io.NopCloser(bytes.NewReader(body))
		response.ContentLength = int64(len(body))
		return response, nil
	})
	client, err := gatewayclient.New(host.URL, "wrong-ack-key", httpClient)
	if err != nil {
		t.Fatal(err)
	}
	content := "Work submitted: commit abc123\n\nFiles:\n- main.go"
	_, err = client.TaskComment(ctx, "demo", task.ID, content, &origin)
	if err == nil {
		t.Fatal("accepted a mismatched committed comment acknowledgement")
	}
	detail, err := store.Task(ctx, "demo", task.ID)
	if err != nil || len(detail.Comments) != 1 || detail.Comments[0].Content != content || detail.Comments[0].Origin == nil || *detail.Comments[0].Origin != origin {
		t.Fatalf("wrong-ack regression did not prove the server committed the exact agent comment: %+v %v", detail, err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (roundTrip roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return roundTrip(request)
}

func gitFixture(t *testing.T, directory, name, remote string) {
	t.Helper()
	requireIntegration(t)
	commands := [][]string{{"init", "-b", "main", directory}, {"-C", directory, "remote", "add", name, remote}}
	for _, args := range commands {
		command := exec.Command("git", args...)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
	}
}

func TestRegisteredSubmissionCommentReceipt(t *testing.T) {
	ctx := t.Context()
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.InsertProject(ctx, storage.Project{Ident: "demo", ChannelName: "demo", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	origin := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "codex", OS: "linux"}
	slot := 1
	registered, err := store.RegisterTarget(auth.WithEnrolledMachine(ctx, uuid.NewString()), "demo", storage.TargetRegistration{Origin: origin, Generation: origin.InstanceID, Slot: &slot}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	task, err := store.InsertTask(ctx, storage.TaskInsert{Project: "demo", Title: "Submission", Reporter: "user"}, &origin)
	if err != nil {
		t.Fatal(err)
	}
	handler, err := server.NewHandler(store, "secret")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(handler)
	defer host.Close()
	client, err := gatewayclient.New(host.URL, "secret", host.Client())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := client.TaskComment(ctx, "demo", task.ID, "Work submitted", &origin)
	if err != nil {
		t.Fatal(err)
	}
	var commentValue storage.TaskComment
	if err := json.Unmarshal(raw, &commentValue); err != nil {
		t.Fatal(err)
	}
	comment := &commentValue
	if comment.Attribution == nil || comment.Attribution.AgentID != registered.Agent.ID || comment.Author != registered.Agent.DisplayName {
		t.Fatalf("unexpected registered attribution: %+v", comment)
	}
	check := func(t *testing.T, item *storage.TaskComment, want bool) {
		t.Helper()
		raw, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		_, err = validateSubmissionComment(raw, task.ID, "Work submitted", origin)
		if (err == nil) != want {
			t.Fatalf("valid=%t: %v; receipt=%+v", want, err, item)
		}
	}
	check(t, comment, true)
	cases := map[string]func(*storage.TaskComment){
		"wrong task":       func(c *storage.TaskComment) { c.TaskID = uuid.NewString() },
		"wrong content":    func(c *storage.TaskComment) { c.Content = "other" },
		"missing id":       func(c *storage.TaskComment) { c.ID = "" },
		"wrong origin":     func(c *storage.TaskComment) { o := *c.Origin; o.InstanceID = uuid.NewString(); c.Origin = &o },
		"spoofed author":   func(c *storage.TaskComment) { c.Author = "spoof" },
		"missing snapshot": func(c *storage.TaskComment) { c.Attribution = nil },
		"missing identity": func(c *storage.TaskComment) { a := *c.Attribution; a.AgentID = ""; c.Attribution = &a },
		"wrong snapshot origin": func(c *storage.TaskComment) {
			a := *c.Attribution
			a.Origin.InstanceID = uuid.NewString()
			c.Attribution = &a
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) { copy := *comment; mutate(&copy); check(t, &copy, false) })
	}
	detail, err := store.Task(ctx, "demo", task.ID)
	if err != nil || len(detail.Comments) != 1 {
		t.Fatalf("expected exactly one persisted comment: %+v %v", detail, err)
	}
}

func TestSubmitTaskAfterFastForwardToIntegrationTarget(t *testing.T) {
	isolateIntegrationGit(t)
	f := newFixture(t)
	store, client, repository, _ := integrationGateway(t, f)
	origin := agent.Origin{SessionID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", InstanceID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", Provider: "codex", OS: "linux"}
	task, err := store.InsertTask(t.Context(), storage.TaskInsert{Project: "demo", Title: "Updated base", Reporter: "test"}, &origin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.TransitionTask(t.Context(), "demo", task.ID, "in_progress", &origin); err != nil {
		t.Fatal(err)
	}
	branch := "amux/" + task.ID
	f.git(t, f.root, "branch", branch)
	f.git(t, f.root, "push", "origin", branch)
	write(t, filepath.Join(f.root, "upstream.txt"), "current main\n")
	f.git(t, f.root, "add", "upstream.txt")
	f.git(t, f.root, "commit", "-m", "Advance main")
	f.git(t, f.root, "push", "origin", "main")
	target := f.head(t)
	f.git(t, f.root, "checkout", branch)
	f.git(t, f.root, "branch", "--set-upstream-to=origin/"+branch)
	f.git(t, f.root, "merge", "--ff-only", "origin/main")
	binding := storage.TaskCheckoutBinding{Repository: repository, Remote: "origin", Branch: branch, Prefix: "amux/", DefaultBranch: "main", Published: true}
	if _, err := client.BindTaskCheckout(t.Context(), "demo", task.ID, binding, origin); err != nil {
		t.Fatal(err)
	}
	// Reproduce the old preflight failure on this otherwise valid base.
	r := &repo{root: f.root}
	if err := r.verifyPublished(t.Context(), "origin", branch, target, true); err == nil {
		t.Fatal("old preflight unexpectedly accepted updated HEAD")
	}
	write(t, filepath.Join(f.root, "task.txt"), "task change\n")
	write(t, filepath.Join(f.root, "unrelated.txt"), "preserve\n")
	receipt, err := SubmitTask(t.Context(), client, Input{Project: "demo", TaskID: task.ID, Root: f.root, Message: "Submit on current main", Paths: []string{"task.txt"}, Origin: &origin}, "")
	if err != nil {
		t.Fatal(err)
	}
	if parent := f.git(t, f.root, "rev-parse", receipt.Reference+"^"); parent != target {
		t.Fatalf("parent=%s target=%s", parent, target)
	}
	if tip := f.git(t, f.remote, "rev-parse", "refs/heads/"+branch); tip != receipt.Reference {
		t.Fatalf("published=%s receipt=%+v", tip, receipt)
	}
	if f.remoteHead(t) != target {
		t.Fatal("submission changed main")
	}
	if status := f.git(t, f.root, "status", "--porcelain"); status != "?? unrelated.txt" {
		t.Fatalf("unrelated work: %s", status)
	}
	saved, err := client.Task(t.Context(), "demo", task.ID)
	if err != nil || saved.Submission == nil || saved.Submission.Commit != receipt.Reference {
		t.Fatalf("task=%+v err=%v", saved, err)
	}
}

func TestSubmissionBaseRejectsUnpublishedHistoryAndMovedTaskTip(t *testing.T) {
	for _, scenario := range []string{"local commit", "moved task tip", "target missing task history", "stale target"} {
		t.Run(scenario, func(t *testing.T) {
			isolateIntegrationGit(t)
			f := newFixture(t)
			branch := "amux/" + taskID()
			f.git(t, f.root, "checkout", "-b", branch)
			f.git(t, f.root, "push", "-u", "origin", branch)
			expected := f.head(t)
			write(t, filepath.Join(f.root, "next.txt"), "next\n")
			f.git(t, f.root, "add", "next.txt")
			f.git(t, f.root, "commit", "-m", "Next")
			head := f.head(t)
			switch scenario {
			case "moved task tip":
				// Change the bare remote without updating local tracking refs.
				f.git(t, f.remote, "fetch", f.root, head)
				f.git(t, f.remote, "update-ref", "refs/heads/"+branch, head)
			case "target missing task history":
				f.git(t, f.remote, "fetch", f.root, head)
				f.git(t, f.remote, "update-ref", "refs/heads/"+branch, head)
				f.git(t, f.root, "fetch", "origin")
				f.git(t, f.root, "reset", "--hard", expected)
			case "stale target":
				f.git(t, f.root, "push", "origin", "HEAD:main")
				// HEAD beyond task but behind main.
				write(t, filepath.Join(f.root, "later.txt"), "later\n")
				f.git(t, f.root, "add", "later.txt")
				f.git(t, f.root, "commit", "-m", "Later main")
				f.git(t, f.root, "push", "origin", "HEAD:main")
				f.git(t, f.root, "reset", "--hard", head)
			}
			r := &repo{root: f.root}
			_, _, err := r.verifySubmissionBase(t.Context(), &storage.TaskCheckoutBinding{Remote: "origin", Branch: branch, IntegrationTarget: "main"}, nil)
			if err == nil {
				t.Fatal("accepted unsafe submission base")
			}
		})
	}
}

func TestSubmissionLeaseRejectsConcurrentContainedAdvance(t *testing.T) {
	isolateIntegrationGit(t)
	f := newFixture(t)
	expected := f.head(t)
	write(t, filepath.Join(f.root, "main.txt"), "main\n")
	f.git(t, f.root, "add", "main.txt")
	f.git(t, f.root, "commit", "-m", "Concurrent advance")
	moved := f.head(t)
	// Remote moves to an ancestor of our eventual commit, a race that a plain
	// fast-forward push would accept despite the expected-tip check.
	f.git(t, f.remote, "fetch", f.root, moved)
	f.git(t, f.remote, "update-ref", "refs/heads/main", moved)
	write(t, filepath.Join(f.root, "task.txt"), "task\n")
	_, err := Submit(t.Context(), Request{Root: f.root, TaskID: taskID(), Message: "Task", Paths: []string{"task.txt"}, NoRebase: true, ExpectedRemoteCommit: expected}, DefaultPreferences(), nil)
	if err == nil || !strings.Contains(err.Error(), "kept locally and was not pushed") {
		t.Fatalf("error=%v", err)
	}
	if f.remoteHead(t) != moved {
		t.Fatal("concurrent remote tip changed")
	}
}

func TestResumeSubmissionAfterFastForwardToIntegrationTarget(t *testing.T) {
	for _, valid := range []bool{true, false} {
		t.Run(map[bool]string{true: "published target", false: "local history"}[valid], func(t *testing.T) {
			isolateIntegrationGit(t)
			f := newFixture(t)
			expected := f.head(t)
			branch := "amux/" + taskID()
			f.git(t, f.root, "branch", branch)
			f.git(t, f.root, "push", "origin", branch)
			write(t, filepath.Join(f.root, "upstream.txt"), "main\n")
			f.git(t, f.root, "add", "upstream.txt")
			f.git(t, f.root, "commit", "-m", "Advance main")
			if valid {
				f.git(t, f.root, "push", "origin", "main")
			}
			f.git(t, f.root, "checkout", branch)
			f.git(t, f.root, "branch", "--set-upstream-to=origin/"+branch)
			f.git(t, f.root, "merge", "--ff-only", "main")
			// Reject publication after committing, leaving the real recovery state.
			hook := filepath.Join(f.remote, "hooks", "pre-receive")
			write(t, hook, "#!/bin/sh\nexit 1\n")
			if err := os.Chmod(hook, 0755); err != nil {
				t.Fatal(err)
			}
			write(t, filepath.Join(f.root, "task.txt"), "task\n")
			req := Request{Root: f.root, TaskID: taskID(), Message: "Task", Paths: []string{"task.txt"}, NoRebase: true, ExpectedRemoteCommit: expected, IntegrationTarget: "main"}
			if _, err := Submit(t.Context(), req, DefaultPreferences(), nil); err == nil {
				t.Fatal("expected rejected push")
			}
			commit := f.head(t)
			if err := os.Remove(hook); err != nil {
				t.Fatal(err)
			}
			req.ExpectedRemoteCommit = ""
			outcome, err := Resume(t.Context(), req, DefaultPreferences(), commit, nil)
			if !valid {
				if err == nil {
					t.Fatal("resumed unpublished history")
				}
				return
			}
			if err != nil || outcome.Reference != commit {
				t.Fatalf("resume=%+v err=%v", outcome, err)
			}
			if tip := f.git(t, f.remote, "rev-parse", "refs/heads/"+branch); tip != commit {
				t.Fatalf("published=%s want=%s", tip, commit)
			}
			if _, err := Resume(t.Context(), req, DefaultPreferences(), commit, nil); err != nil {
				t.Fatalf("idempotent resume: %v", err)
			}
		})
	}
}

// A review or integration evaluation starts on a branch origin does not have
// yet. Its first submission creates that branch at the new commit.
func TestSubmitTaskCreatesUnpublishedBranchOnFirstCommit(t *testing.T) {
	isolateIntegrationGit(t)
	f := newFixture(t)
	store, client, repository, _ := integrationGateway(t, f)
	origin := agent.Origin{SessionID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", InstanceID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", Provider: "codex", OS: "linux"}
	base := f.head(t)
	start := func(labels ...string) (string, Input) {
		t.Helper()
		task, err := store.InsertTask(t.Context(), storage.TaskInsert{Project: "demo", Title: "Checkout", Reporter: "test", Labels: labels}, &origin)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.TransitionTask(t.Context(), "demo", task.ID, "in_progress", &origin); err != nil {
			t.Fatal(err)
		}
		branch := "amux/" + task.ID
		f.git(t, f.root, "checkout", "-B", branch, base)
		f.git(t, f.root, "config", "branch."+branch+".remote", "origin")
		f.git(t, f.root, "config", "branch."+branch+".merge", "refs/heads/"+branch)
		binding := storage.TaskCheckoutBinding{Repository: repository, Remote: "origin", Branch: branch, Prefix: "amux/", DefaultBranch: "main", Published: true}
		if _, err := client.BindTaskCheckout(t.Context(), "demo", task.ID, binding, origin); err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(f.root, "task.txt"), "correction\n")
		return branch, Input{Project: "demo", TaskID: task.ID, Root: f.root, Message: "Correct the integration", Paths: []string{"task.txt"}, Origin: &origin}
	}
	unpublished := func(branch string) {
		t.Helper()
		if tip := f.git(t, f.remote, "for-each-ref", "refs/heads/"+branch); tip != "" {
			t.Fatalf("rejected submission published %q", tip)
		}
	}
	// An ordinary task whose published branch was deleted and pruned may not
	// recreate it from the base branch.
	branch, input := start()
	if _, err := SubmitTask(t.Context(), client, input, ""); err == nil {
		t.Fatal("ordinary task recreated its missing branch")
	}
	unpublished(branch)

	branch, input = start("task-review")
	// History known only through a stale tracking ref may not start the branch,
	// whether the submission commits it or resumes a commit made on top of it.
	f.git(t, f.root, "commit", "--allow-empty", "-m", "Local only")
	f.git(t, f.root, "update-ref", "refs/remotes/origin/stale", "HEAD")
	if _, err := SubmitTask(t.Context(), client, input, ""); err == nil {
		t.Fatal("unpublished local history started the task branch")
	}
	f.git(t, f.root, "add", "task.txt")
	f.git(t, f.root, "commit", "-m", "Correct the integration\n\nAmuxID: "+input.TaskID)
	resume := input
	resume.Message, resume.ResumeCommit = "", f.head(t)
	if _, err := SubmitTask(t.Context(), client, resume, ""); err == nil {
		t.Fatal("resume published history from a stale tracking ref")
	}
	unpublished(branch)
	f.git(t, f.root, "reset", base)
	// A rejected first push leaves the commit local; resuming publishes it.
	hook := filepath.Join(f.remote, "hooks", "pre-receive")
	write(t, hook, "#!/bin/sh\nexit 1\n")
	if err := os.Chmod(hook, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := SubmitTask(t.Context(), client, input, ""); err == nil || !strings.Contains(err.Error(), "kept locally and was not pushed") {
		t.Fatalf("rejected push error=%v", err)
	}
	if err := os.Remove(hook); err != nil {
		t.Fatal(err)
	}
	commit := f.head(t)
	// A branch another writer creates between the absence check and the push
	// is not fast-forwarded.
	f.git(t, f.remote, "update-ref", "refs/heads/"+branch, base)
	resume.ResumeCommit = commit
	r := &repo{root: f.root}
	if _, err := r.publishSubmission(t.Context(), upstream{"origin", "refs/heads/" + branch}, commit, input.TaskID, nil, true, "", true); err == nil {
		t.Fatal("first publication advanced a branch another writer created")
	}
	if tip := f.git(t, f.remote, "rev-parse", "refs/heads/"+branch); tip != base {
		t.Fatalf("concurrently created branch moved to %s", tip)
	}
	f.git(t, f.remote, "update-ref", "-d", "refs/heads/"+branch)
	receipt, err := SubmitTask(t.Context(), client, resume, "")
	if err != nil {
		t.Fatal(err)
	}
	if parent := f.git(t, f.root, "rev-parse", receipt.Reference+"^"); parent != base || receipt.Reference != commit {
		t.Fatalf("parent=%s base=%s receipt=%+v", parent, base, receipt)
	}
	if tip := f.git(t, f.remote, "rev-parse", "refs/heads/"+branch); tip != receipt.Reference {
		t.Fatalf("published=%s receipt=%+v", tip, receipt)
	}
	saved, err := client.Task(t.Context(), "demo", input.TaskID)
	if err != nil || saved.Submission == nil || saved.Submission.Commit != receipt.Reference {
		t.Fatalf("task=%+v err=%v", saved, err)
	}
}
