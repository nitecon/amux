package worker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nitecon/amux/conversation"
	"github.com/nitecon/amux/providers"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worksubmission"
)

type approvalRecorder struct {
	providers.Session
	resolved   []string
	resolveErr error
}

func (s *approvalRecorder) ResolvePermission(_ context.Context, requestID, optionID string) error {
	s.resolved = append(s.resolved, requestID+"/"+optionID)
	return s.resolveErr
}

func TestToolApprovalsResolveMatchingRequestsAndForwardOthers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "work-preferences.json")
	if err := worksubmission.AddToolApproval(path, "git grep *"); err != nil {
		t.Fatal(err)
	}
	var forwarded []string
	approvals := &toolApprovals{path: path}
	sink := approvals.sink(func(_ context.Context, event conversation.Event) error {
		forwarded = append(forwarded, event.RequestID)
		return nil
	})
	var session providers.Session = &approvalRecorder{}
	approvals.session.Store(&session)
	options := []conversation.PermissionOption{{ID: "allow-once", Kind: "allow_once"}, {ID: "deny", Kind: "reject_once"}}
	request := func(id, command string) conversation.Event {
		data, _ := json.Marshal(map[string]any{"tool_name": "Bash", "input": map[string]string{"command": command}})
		return conversation.Event{Kind: "permission", RequestID: id, Data: data, Options: options}
	}
	for _, event := range []conversation.Event{request("1", "git grep -i foo"), request("2", "git log"), request("3", "git grep x; rm -rf ~")} {
		if err := sink(context.Background(), event); err != nil {
			t.Fatal(err)
		}
	}
	if got := session.(*approvalRecorder).resolved; len(got) != 1 || got[0] != "1/allow-once" {
		t.Fatalf("resolved = %q", got)
	}
	if len(forwarded) != 2 || forwarded[0] != "2" || forwarded[1] != "3" {
		t.Fatalf("forwarded = %q", forwarded)
	}
}

func TestOpenWithToolApprovalsUsesPermissionCWDAndFallback(t *testing.T) {
	path := filepath.Join(t.TempDir(), "work-preferences.json")
	root := filepath.Join(t.TempDir(), "repo")
	other := filepath.Join(t.TempDir(), "other")
	if err := worksubmission.AddDirectoryToolApproval(path, root, "git log *"); err != nil {
		t.Fatal(err)
	}
	requestData, err := json.Marshal(map[string]any{"command": []string{"git", "log", "-3"}, "cwd": root})
	if err != nil {
		t.Fatal(err)
	}
	request := conversation.Event{Kind: "permission", RequestID: "cwd", Data: requestData, Options: []conversation.PermissionOption{{ID: "allow", Kind: "allow_once"}}}
	var sink conversation.Sink
	session := &approvalRecorder{}
	forwarded := 0
	open := OpenWithToolApprovals(func(_ context.Context, _ storage.WorkerRun, got conversation.Sink) (providers.Session, error) {
		sink = got
		return session, nil
	}, path)
	run := storage.WorkerRun{Directory: other}
	if _, err := open(context.Background(), run, func(context.Context, conversation.Event) error { forwarded++; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := sink(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	if len(session.resolved) != 1 {
		t.Fatalf("scoped request not approved: %v", session.resolved)
	}
	// A request whose actual cwd differs from the saved scope must be forwarded.
	request.RequestID = "mismatch"
	request.Data, err = json.Marshal(map[string]any{"command": []string{"git", "log", "-3"}, "cwd": other})
	if err != nil {
		t.Fatal(err)
	}
	if err := sink(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	if len(session.resolved) != 1 || forwarded != 1 {
		t.Fatalf("mismatched cwd forwarded=%v resolved=%v", forwarded, session.resolved)
	}
	// Rules are loaded for every permission event, so adding one after Open takes effect.
	if err := worksubmission.AddDirectoryToolApproval(path, other, "git log *"); err != nil {
		t.Fatal(err)
	}
	request.RequestID = "added-after-open"
	if err := sink(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	if len(session.resolved) != 2 {
		t.Fatalf("new rule was not applied after open: %v", session.resolved)
	}
	// A failed ResolvePermission must retain the normal user decision path.
	session.resolveErr = errors.New("provider rejected resolution")
	request.RequestID = "resolve-error"
	if err := sink(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	if forwarded != 2 || len(session.resolved) != 3 {
		t.Fatalf("failed resolution forwarded=%v resolved=%v", forwarded, session.resolved)
	}
	// When cwd is omitted, the saved run directory scopes the decision.
	session.resolveErr = nil
	request.RequestID = "fallback"
	request.Data, err = json.Marshal(map[string]any{"command": []string{"git", "log", "-3"}})
	if err != nil {
		t.Fatal(err)
	}
	run.Directory = root
	if _, err := open(context.Background(), run, func(context.Context, conversation.Event) error { forwarded++; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := sink(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	if forwarded != 2 || len(session.resolved) != 4 {
		t.Fatalf("fallback forwarded=%v resolved=%v", forwarded, session.resolved)
	}
}

func TestToolApprovalsAllowAmuxByDefaultAndInheritMainCheckoutRules(t *testing.T) {
	main := filepath.Join(t.TempDir(), "main")
	runGit(t, filepath.Dir(main), "init", "-q", "-b", "main", main)
	runGit(t, main, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "base")
	main, err := filepath.EvalSymlinks(main)
	if err != nil {
		t.Fatal(err)
	}
	task := filepath.Join(filepath.Dir(main), "task")
	other := filepath.Join(filepath.Dir(main), "other")
	runGit(t, main, "worktree", "add", "-q", "-b", "task", task)
	runGit(t, main, "worktree", "add", "-q", "-b", "other", other)
	// Amux marks the worktrees it creates for a task; "other" is the user's own.
	if err := os.WriteFile(filepath.Join(main, ".git", "worktrees", "task", "amux-managed-worktree"), []byte("managed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The desktop saves a rule for the main checkout; no rule names Amux.
	path := filepath.Join(t.TempDir(), "work-preferences.json")
	if err := worksubmission.AddDirectoryToolApproval(path, main, "go test *"); err != nil {
		t.Fatal(err)
	}
	options := []conversation.PermissionOption{{ID: "allow", Kind: "allow_once"}, {ID: "deny", Kind: "reject_once"}}
	// decide opens a session for run and returns what it resolved and forwarded.
	decide := func(run storage.WorkerRun, requests map[string]map[string]any) (resolved, forwarded []string) {
		t.Helper()
		var sink conversation.Sink
		session := &approvalRecorder{}
		open := OpenWithToolApprovals(func(_ context.Context, _ storage.WorkerRun, got conversation.Sink) (providers.Session, error) {
			sink = got
			return session, nil
		}, path)
		if _, err := open(context.Background(), run, func(_ context.Context, event conversation.Event) error {
			forwarded = append(forwarded, event.RequestID)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		for id, data := range requests {
			raw, err := json.Marshal(data)
			if err != nil {
				t.Fatal(err)
			}
			if err := sink(context.Background(), conversation.Event{Kind: "permission", RequestID: id, Data: raw, Options: options}); err != nil {
				t.Fatal(err)
			}
		}
		slices.Sort(session.resolved)
		slices.Sort(forwarded)
		return session.resolved, forwarded
	}
	bash := func(command string) map[string]any {
		return map[string]any{"tool_name": "Bash", "input": map[string]string{"command": command}}
	}
	requests := map[string]map[string]any{
		"mcp":             {"tool_name": "mcp__amux__task_comment", "input": map[string]string{"id": "t"}},
		"cli":             bash("amux tools grep TODO"),
		"fetch":           {"command": "/bin/bash -lc 'git fetch origin'", "cwd": task},
		"merge":           {"command": "/bin/bash -lc 'git merge --no-edit origin/main'", "cwd": task},
		"add":             bash("git add -A"),
		"commit":          bash("git commit --no-edit"),
		"saved":           {"command": "go test ./...", "cwd": task},
		"cli-elsewhere":   {"command": "amux tools grep TODO", "cwd": t.TempDir()},
		"merge-elsewhere": {"command": "git merge --no-edit origin/main", "cwd": main},
		"merge-other":     bash("git merge --no-edit origin/release"),
		"merge-extra":     bash("git merge --no-edit origin/main --strategy=ours"),
		"push":            bash("git push origin HEAD"),
		"unmatched":       {"command": "rm -rf build", "cwd": task},
	}
	denied := []string{"cli-elsewhere", "merge-elsewhere", "merge-extra", "merge-other", "push", "unmatched"}
	claude := storage.WorkerRun{Directory: task, IntegrationTarget: "main"}
	claude.Owner.Provider = "claude"
	resolved, forwarded := decide(claude, requests)
	if want := []string{"add/allow", "cli/allow", "commit/allow", "fetch/allow", "mcp/allow", "merge/allow", "saved/allow"}; !slices.Equal(resolved, want) {
		t.Fatalf("claude task resolved = %q, want %q", resolved, want)
	}
	if !slices.Equal(forwarded, denied) {
		t.Fatalf("claude task forwarded = %q, want %q", forwarded, denied)
	}
	// Codex commits inside its sandbox, so add and commit are not approved for it.
	codex := claude
	codex.Owner.Provider = "codex"
	if resolved, _ := decide(codex, requests); !slices.Equal(resolved, []string{"cli/allow", "fetch/allow", "mcp/allow", "merge/allow", "saved/allow"}) {
		t.Fatalf("codex task resolved = %q", resolved)
	}
	// A worktree Amux does not manage gets the Amux surface but no Git rule.
	unmanaged := claude
	unmanaged.Directory = other
	if resolved, _ := decide(unmanaged, requests); !slices.Equal(resolved, []string{"cli/allow", "mcp/allow", "saved/allow"}) {
		t.Fatalf("unmanaged worktree resolved = %q", resolved)
	}
	// A standalone conversation in the task worktree gets only the Amux tools
	// and the rules the user saved.
	standalone := claude
	standalone.Standalone = true
	if resolved, _ := decide(standalone, requests); !slices.Equal(resolved, []string{"mcp/allow", "saved/allow"}) {
		t.Fatalf("standalone resolved = %q", resolved)
	}
	// Built-in rules do not depend on a readable preferences file.
	if err := os.WriteFile(path, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if resolved, _ := decide(claude, map[string]map[string]any{"mcp": requests["mcp"], "saved": requests["saved"]}); !slices.Equal(resolved, []string{"mcp/allow"}) {
		t.Fatalf("with a broken preferences file resolved = %q", resolved)
	}
}
