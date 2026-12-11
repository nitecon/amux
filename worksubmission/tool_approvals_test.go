package worksubmission

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nitecon/amux/conversation"
)

func TestToolApprovalSubjectReadsEachProviderShape(t *testing.T) {
	for name, test := range map[string]struct{ data, want string }{
		"claude bash":          {`{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"git  grep -i\tfoo"}}`, "git  grep -i\tfoo"},
		"claude tool":          {`{"subtype":"can_use_tool","tool_name":"WebFetch","input":{"url":"https://x"}}`, "WebFetch"},
		"codex command":        {`{"threadId":"t","command":"git log -3"}`, "git log -3"},
		"codex argv":           {`{"command":["git","log","-3"]}`, "git log -3"},
		"codex bash wrapper":   {`{"command":"/bin/bash -lc 'git fetch origin'","cwd":"/w"}`, "git fetch origin"},
		"codex pwsh wrapper":   {`{"command":"\"C:\\\\Program Files\\\\PowerShell\\\\7\\\\pwsh.exe\" -NoProfile -Command \"git fetch origin\""}`, "git fetch origin"},
		"codex chained script": {`{"command":"/bin/bash -lc 'git fetch origin; rm -rf ~'"}`, "git fetch origin; rm -rf ~"},
		"codex nested quotes":  {`{"command":"/bin/bash -lc 'echo '\"'\"'x'\"'\"''"}`, `/bin/bash -lc 'echo '"'"'x'"'"''`},
		"not a shell":          {`{"command":"env X=1 evil -c 'git fetch origin'"}`, "env X=1 evil -c 'git fetch origin'"},
		"codex file":           {`{"threadId":"t","reason":"edit"}`, ""},
		"acp raw command":      {`{"toolCall":{"name":"run_command","rawInput":{"command":"git status"}}}`, "git status"},
		"acp tool":             {`{"toolCall":{"name":"read_file"}}`, "read_file"},
		"invalid":              {`not json`, ""},
	} {
		if got := ToolApprovalSubject(conversation.Event{Data: json.RawMessage(test.data)}); got != test.want {
			t.Errorf("%s: subject = %q, want %q", name, got, test.want)
		}
	}
}

func TestDirectoryToolApprovalsMergeGlobalsAndMatchOnlyCleanedExactDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "prefs.json")
	root := filepath.Join(t.TempDir(), "checkout")
	if err := AddToolApproval(path, "WebFetch"); err != nil {
		t.Fatal(err)
	}
	if err := AddDirectoryToolApproval(path, filepath.Join(root, "."), "git log *"); err != nil {
		t.Fatal(err)
	}
	if err := AddDirectoryToolApproval(path, root, "git log *"); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		directory string
		want      []string
	}{
		{root, []string{"WebFetch", "git log *"}},
		{filepath.Join(root, "nested"), []string{"WebFetch"}},
		{"relative", []string{"WebFetch"}},
	} {
		got, err := LoadDirectoryToolApprovals(path, test.directory)
		if err != nil || !slices.Equal(got, test.want) {
			t.Errorf("rules for %q = %q, %v; want %q", test.directory, got, err, test.want)
		}
	}
	for _, bad := range []string{"", "relative"} {
		if err := AddDirectoryToolApproval(path, bad, "git log"); err == nil {
			t.Errorf("accepted non-absolute directory %q", bad)
		}
	}
}

func TestToolApprovalDirectoryUsesActualProviderCWD(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "repo")
	other := filepath.Join(t.TempDir(), "other")
	fallback := filepath.Join(t.TempDir(), "fallback")
	for _, test := range []struct {
		data           any
		fallback, want string
	}{
		{map[string]any{"cwd": filepath.Join(repo, "sub", "..")}, fallback, repo},
		{map[string]any{"input": map[string]string{"cwd": other}}, fallback, other},
		{map[string]any{"toolCall": map[string]any{"rawInput": map[string]string{"cwd": repo}}}, fallback, repo},
		{map[string]any{}, filepath.Join(fallback, "."), fallback},
		{map[string]any{"cwd": "relative"}, fallback, ""},
	} {
		data, err := json.Marshal(test.data)
		if err != nil {
			t.Fatal(err)
		}
		got := ToolApprovalDirectory(conversation.Event{Data: data}, test.fallback)
		if got != test.want {
			t.Errorf("directory = %q, want %q", got, test.want)
		}
	}
}

func TestMatchToolApprovalUsesLiteralGlobAndRejectsShellControl(t *testing.T) {
	rules := []string{"git grep *", "WebFetch"}
	for subject, want := range map[string]bool{
		"git grep -i foo":          true,
		"git grep":                 false,
		"git log":                  false,
		"WebFetch":                 true,
		"git grep x; rm -rf ~":     false,
		"git grep x && rm -rf ~":   false,
		"git grep x | sh":          false,
		"git grep $(whoami)":       false,
		"git grep `whoami`":        false,
		"git grep x > /etc/passwd": false,
		"git grep x\nrm -rf ~":     false,
		"git grep [a].*(literal)?": true,
		"xgit grep foo":            false,
		"":                         false,
	} {
		if got := MatchToolApproval(rules, subject); got != want {
			t.Errorf("match %q = %v, want %v", subject, got, want)
		}
	}
	if MatchToolApproval([]string{"git (log)?"}, "git ") {
		t.Fatal("regular expression syntax in a rule must be literal")
	}
}

func TestMatchToolApprovalKeepsWhitespaceAndQuotesLiteral(t *testing.T) {
	for _, test := range []struct {
		rule, subject string
		want          bool
	}{
		{"printf 'a b'", "printf 'a b'", true},
		{"printf 'a b'", "printf 'a  b'", false},
		{"cat 'my file.txt'", "cat 'my  file.txt'", false},
		{"cat 'my file.txt'", "cat my file.txt", false},
		{"git log -3", "git  log -3", false},
		{"git log -3", "git\tlog -3", false},
		{"git log *", "git log  -3", true},
		{"printf *", "printf 'a  b'", true},
	} {
		if got := MatchToolApproval([]string{test.rule}, test.subject); got != test.want {
			t.Errorf("rule %q match %q = %v, want %v", test.rule, test.subject, got, test.want)
		}
	}
}

func TestAddToolApprovalConcurrentSavesKeepEveryRule(t *testing.T) {
	path := filepath.Join(t.TempDir(), "work-preferences.json")
	if err := SavePreferences(path, Preferences{Mode: PullRequestMode, BranchPrefix: "x/"}); err != nil {
		t.Fatal(err)
	}
	const count = 30
	var wait sync.WaitGroup
	errs := make(chan error, count+1)
	for i := range count {
		wait.Add(1)
		go func() {
			defer wait.Done()
			errs <- AddToolApproval(path, fmt.Sprintf("tool-%d", i))
		}()
	}
	wait.Add(1)
	go func() {
		defer wait.Done()
		errs <- SavePreferences(path, Preferences{Mode: PullRequestMode, BranchPrefix: "y/"})
	}()
	wait.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	rules, err := LoadToolApprovals(path)
	if err != nil || len(rules) != count {
		t.Fatalf("saved %d of %d rules: %v", len(rules), count, err)
	}
	if preferences, err := LoadPreferences(path); err != nil || preferences.BranchPrefix != "y/" {
		t.Fatalf("concurrent preference save lost: %+v, %v", preferences, err)
	}
}

func TestToolApprovalOptionSelectsAllowOnce(t *testing.T) {
	event := conversation.Event{Kind: "permission", Data: json.RawMessage(`{"command":"git log -3"}`),
		Options: []conversation.PermissionOption{{ID: "decline", Kind: "reject_once"}, {ID: "accept", Kind: "allow_once"}}}
	if got := ToolApprovalOption([]string{"git log *"}, event); got != "accept" {
		t.Fatalf("option = %q, want accept", got)
	}
	if got := ToolApprovalOption([]string{"git status"}, event); got != "" {
		t.Fatalf("unmatched option = %q", got)
	}
	event.Options = event.Options[:1]
	if got := ToolApprovalOption([]string{"git log *"}, event); got != "" {
		t.Fatalf("request without allow_once option = %q", got)
	}
}

func TestAddToolApprovalPreservesWorkSubmissionAndDeduplicates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "work-preferences.json")
	if err := SavePreferences(path, Preferences{Mode: PullRequestMode, BranchPrefix: "x/"}); err != nil {
		t.Fatal(err)
	}
	for _, rule := range []string{"  git grep * ", "git grep *", "WebFetch"} {
		if err := AddToolApproval(path, rule); err != nil {
			t.Fatal(err)
		}
	}
	rules, err := LoadToolApprovals(path)
	if err != nil || !slices.Equal(rules, []string{"git grep *", "WebFetch"}) {
		t.Fatalf("rules = %q, %v", rules, err)
	}
	preferences, err := LoadPreferences(path)
	if err != nil || preferences.Mode != PullRequestMode || preferences.BranchPrefix != "x/" {
		t.Fatalf("work submission preferences changed: %+v, %v", preferences, err)
	}
	if err := SavePreferences(path, Preferences{Mode: CommitAndPush, BranchPrefix: "y/"}); err != nil {
		t.Fatal(err)
	}
	if rules, _ := LoadToolApprovals(path); len(rules) != 2 {
		t.Fatalf("saving work submission dropped rules: %q", rules)
	}
	for _, bad := range []string{"", "  ", "*", "git grep * | sh", "git log; rm"} {
		if err := AddToolApproval(path, bad); err == nil {
			t.Errorf("rule %q was accepted", bad)
		}
	}
	if err := os.WriteFile(path, []byte(`{"tool_approvals":"git *"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := AddToolApproval(path, "git log"); err == nil {
		t.Fatal("invalid existing rules were overwritten")
	}
}

func TestToolApprovalRuleDraftKeepsRequestAsteriskLiteral(t *testing.T) {
	path := filepath.Join(t.TempDir(), "work-preferences.json")
	subject := `git grep 'a*b' C:\\x\*`
	draft := ToolApprovalRuleDraft(subject)
	if err := AddToolApproval(path, draft); err != nil {
		t.Fatal(err)
	}
	if err := AddToolApproval(path, "git log *"); err != nil {
		t.Fatal(err)
	}
	rules, err := LoadToolApprovals(path)
	if err != nil {
		t.Fatal(err)
	}
	for subject, want := range map[string]bool{
		subject:                   true,  // unchanged draft approves exactly this request
		`git grep 'acb' C:\\x\*`:  false, // request "*" stays literal
		`git grep 'a*b' C:\\x\yz`: false,
		"git log -3 --oneline":    true, // user-typed "*" widens
		"git log":                 false,
	} {
		if got := MatchToolApproval(rules, subject); got != want {
			t.Errorf("match %q = %v, want %v", subject, got, want)
		}
	}
	if !MatchToolApproval([]string{`a\\*`}, `a\anything`) {
		t.Error(`"\\" followed by "*" must be a literal backslash then a wildcard`)
	}
}

func TestAddDirectoryToolApprovalPreservesPreferencesAndRejectsInvalidExistingData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "work-preferences.json")
	repo := filepath.Join(t.TempDir(), "repo")
	other := filepath.Join(t.TempDir(), "other")
	if err := SavePreferences(path, Preferences{Mode: PullRequestMode, BranchPrefix: "x/"}); err != nil {
		t.Fatal(err)
	}
	for _, entry := range []struct{ dir, rule string }{
		{repo, "  git status  "},
		{repo, "git status"},
		{repo, "git diff *"},
		{other, "go test *"},
	} {
		if err := AddDirectoryToolApproval(path, entry.dir, entry.rule); err != nil {
			t.Fatal(err)
		}
	}
	if rules, err := LoadDirectoryToolApprovals(path, repo); err != nil || !slices.Equal(rules, []string{"git status", "git diff *"}) {
		t.Fatalf("repo rules = %q, %v", rules, err)
	}
	if rules, err := LoadDirectoryToolApprovals(path, other); err != nil || !slices.Equal(rules, []string{"go test *"}) {
		t.Fatalf("other rules = %q, %v", rules, err)
	}
	if preferences, err := LoadPreferences(path); err != nil || preferences.Mode != PullRequestMode || preferences.BranchPrefix != "x/" {
		t.Fatalf("work submission preferences changed: %+v, %v", preferences, err)
	}
	if err := AddDirectoryToolApproval("", repo, "git log"); err == nil {
		t.Error("empty preferences path was accepted")
	}
	for _, bad := range []string{"", "  ", "*", "git log; rm"} {
		if err := AddDirectoryToolApproval(path, repo, bad); err == nil {
			t.Errorf("rule %q was accepted", bad)
		}
	}
	for name, payload := range map[string]string{
		"invalid tool_approvals":           `{"tool_approvals":"git *"}`,
		"invalid directory_tool_approvals": `{"directory_tool_approvals":"bad"}`,
		"invalid json":                     `{not json`,
	} {
		invalidPath := filepath.Join(t.TempDir(), "invalid.json")
		if err := os.WriteFile(invalidPath, []byte(payload), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := AddDirectoryToolApproval(invalidPath, repo, "git log"); err == nil {
			t.Errorf("%s: invalid existing preferences were overwritten", name)
		}
	}
}

func TestReplaceToolApprovalEditsAndRemovesGlobalAndDirectoryRules(t *testing.T) {
	path := filepath.Join(t.TempDir(), "work-preferences.json")
	project := filepath.Join(t.TempDir(), "project")
	const initial = `{"work_submission":{"mode":"pull_request","branch_prefix":"amux/"},"tool_approvals":["bash *","git status"],"directory_tool_approvals":[{"directory":%q,"rules":["git log *","go test *"]}]}`
	if err := os.WriteFile(path, []byte(fmt.Sprintf(initial, project)), 0600); err != nil {
		t.Fatal(err)
	}
	saved, err := SavedToolApprovals(path)
	want := []DirectoryToolApproval{{Rules: []string{"bash *", "git status"}}, {Directory: project, Rules: []string{"git log *", "go test *"}}}
	if err != nil || !reflect.DeepEqual(saved, want) {
		t.Fatalf("saved rules = %+v, %v", saved, err)
	}
	for _, change := range []struct{ directory, rule, replacement string }{
		{"", "bash *", "bash -n *"},         // edit a global rule
		{"", "git status", ""},              // remove a global rule
		{project, "git log *", "go test *"}, // editing onto an existing rule leaves one copy
		{project, "go test *", ""},          // removing the last rule drops the directory
	} {
		if err := ReplaceToolApproval(path, change.directory, change.rule, change.replacement); err != nil {
			t.Fatalf("replace %+v: %v", change, err)
		}
	}
	saved, err = SavedToolApprovals(path)
	if want := []DirectoryToolApproval{{Rules: []string{"bash -n *"}}}; err != nil || !reflect.DeepEqual(saved, want) {
		t.Fatalf("rules after changes = %+v, %v", saved, err)
	}
	if got, err := LoadPreferences(path); err != nil || got.Mode != PullRequestMode {
		t.Fatalf("rule changes lost work submission preferences: %+v, %v", got, err)
	}
	before, _ := os.ReadFile(path)
	if err := ReplaceToolApproval(path, "", "bash -n *", "*"); err == nil {
		t.Fatal("replacement that names no command was saved")
	}
	if err := ReplaceToolApproval(path, "", "git status", ""); err == nil || !strings.Contains(err.Error(), "no longer saved") {
		t.Fatalf("removing an absent rule = %v", err)
	}
	if err := ReplaceToolApproval(path, project, "go test *", ""); err == nil {
		t.Fatal("removing a rule from an absent directory succeeded")
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Fatalf("refused changes rewrote the file: %s", after)
	}
}

func TestBuiltinToolApprovalsAllowAmuxSurfaceThroughTheSharedMatcher(t *testing.T) {
	options := []conversation.PermissionOption{{ID: "allow", Kind: "allow_once"}, {ID: "deny", Kind: "reject_once"}}
	elsewhere := TaskApprovalScope{ManagedWorktree: true, IntegrationTarget: "main", Provider: "claude"}
	checkout := TaskApprovalScope{InCheckout: true}
	codex := TaskApprovalScope{InCheckout: true, ManagedWorktree: true, IntegrationTarget: "main", Provider: "codex"}
	claude := TaskApprovalScope{InCheckout: true, ManagedWorktree: true, IntegrationTarget: "release/1.x", Provider: "claude"}
	bash := func(command string) string {
		raw, _ := json.Marshal(map[string]any{"tool_name": "Bash", "input": map[string]string{"command": command}})
		return string(raw)
	}
	for name, test := range map[string]struct {
		data  string
		scope TaskApprovalScope
		want  string
	}{
		"amux mcp tool":        {`{"tool_name":"mcp__amux__task_get","input":{"id":"t"}}`, elsewhere, "allow"},
		"amux mcp submit":      {`{"tool_name":"mcp__amux__submit_work","input":{}}`, TaskApprovalScope{}, "allow"},
		"other mcp server":     {`{"tool_name":"mcp__other__task_get","input":{}}`, claude, ""},
		"amux cli in checkout": {bash("amux tools grep TODO"), checkout, "allow"},
		"amux cli elsewhere":   {bash("amux tools grep TODO"), elsewhere, ""},
		"amux update":          {bash("amux update"), claude, ""},
		"amux chained":         {bash("amux tools grep x; rm -rf ~"), claude, ""},
		"unrelated command":    {bash("rm -rf build"), claude, ""},

		"fetch in task worktree":         {`{"command":"/bin/bash -lc 'git fetch origin'"}`, codex, "allow"},
		"merge target in task worktree":  {`{"command":"/bin/bash -lc 'git merge --no-edit origin/main'"}`, codex, "allow"},
		"claude merge of its target":     {bash("git merge --no-edit origin/release/1.x"), claude, "allow"},
		"claude finishes merge: add":     {bash("git add -A"), claude, "allow"},
		"claude finishes merge: commit":  {bash("git commit --no-edit"), claude, "allow"},
		"codex add stays in its sandbox": {`{"command":"git add -A"}`, codex, ""},
		"codex commit is not approved":   {`{"command":"git commit --no-edit"}`, codex, ""},

		"fetch outside the task worktree":  {bash("git fetch origin"), elsewhere, ""},
		"merge outside the task worktree":  {bash("git merge --no-edit origin/main"), elsewhere, ""},
		"fetch in an unmanaged checkout":   {bash("git fetch origin"), checkout, ""},
		"merge in an unmanaged checkout":   {bash("git merge --no-edit origin/main"), checkout, ""},
		"commit in an unmanaged checkout":  {bash("git commit --no-edit"), TaskApprovalScope{InCheckout: true, Provider: "claude"}, ""},
		"fetch with extra arguments":       {bash("git fetch origin --upload-pack=evil"), claude, ""},
		"fetch of another remote":          {bash("git fetch upstream"), claude, ""},
		"bare fetch":                       {bash("git fetch"), claude, ""},
		"merge of a different branch":      {bash("git merge --no-edit origin/main"), claude, ""},
		"merge of a longer branch name":    {bash("git merge --no-edit origin/release/1.x-evil"), claude, ""},
		"merge with extra arguments":       {bash("git merge --no-edit origin/release/1.x -X theirs"), claude, ""},
		"merge without --no-edit":          {bash("git merge origin/release/1.x"), claude, ""},
		"merge with an unknown target":     {bash("git merge --no-edit origin/"), TaskApprovalScope{InCheckout: true, ManagedWorktree: true, Provider: "claude"}, ""},
		"add of chosen paths":              {bash("git add -A ../other"), claude, ""},
		"commit with a message":            {bash("git commit --no-edit --amend"), claude, ""},
		"push":                             {bash("git push origin HEAD"), claude, ""},
		"force push":                       {bash("git push --force"), claude, ""},
		"reset":                            {bash("git reset --hard origin/release/1.x"), claude, ""},
		"clean":                            {bash("git clean -fdx"), claude, ""},
		"rebase":                           {bash("git rebase origin/release/1.x"), claude, ""},
		"git in another checkout":          {bash("git -C /other merge --no-edit origin/release/1.x"), claude, ""},
		"wildcard branch is not a pattern": {bash("git merge --no-edit origin/anything"), TaskApprovalScope{InCheckout: true, ManagedWorktree: true, IntegrationTarget: "*", Provider: "claude"}, ""},
	} {
		event := conversation.Event{Kind: "permission", Data: json.RawMessage(test.data), Options: options}
		if got := ToolApprovalOption(BuiltinToolApprovals(test.scope), event); got != test.want {
			t.Errorf("%s: option = %q, want %q", name, got, test.want)
		}
	}
}
