package worker

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/nitecon/amux/providers"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tasks/submission"
	"github.com/nitecon/amux/worker/conversation"
	"github.com/nitecon/amux/worker/identity/agent"
)

type identityPromptSession struct {
	waitingPresenceSession
	prompts []string
}

func (s *identityPromptSession) Prompt(_ context.Context, text string) (string, error) {
	s.prompts = append(s.prompts, text)
	return "done", nil
}

func TestIdentitySessionIncludesCurrentFactsForArbitraryFirstPrompt(t *testing.T) {
	provider := &identityPromptSession{}
	session := &identitySession{Session: provider, identity: `{"session_id":"current-session","instance_id":"current-instance"}`}
	if _, err := session.Prompt(t.Context(), "Explain the checkout policy"); err != nil {
		t.Fatal(err)
	}
	if _, err := session.Prompt(t.Context(), "Explain the follow-up policy"); err != nil {
		t.Fatal(err)
	}
	if len(provider.prompts) != 2 || !strings.HasPrefix(provider.prompts[0], "[Current Amux worker identity]") ||
		!strings.Contains(provider.prompts[0], "current-instance") || !strings.HasSuffix(provider.prompts[0], "Explain the checkout policy") ||
		provider.prompts[1] != "Explain the follow-up policy" {
		t.Fatalf("provider prompts: %+v", provider.prompts)
	}
}

func TestLargeRepositoryCommitGuidance(t *testing.T) {
	for _, tt := range []struct{ name, required, handoff string }{
		{name: "review", required: strings.Repeat("a", 40)},
		{name: "handoff", handoff: strings.Repeat("b", 40)},
		{name: "review after handoff", required: strings.Repeat("a", 40), handoff: strings.Repeat("b", 40)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			provider := &identityPromptSession{}
			session := &identitySession{Session: provider, identity: "worker", largeRepository: true, requiredCommit: tt.required, handoffCommit: tt.handoff}
			if _, err := session.Prompt(t.Context(), "Start task"); err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{"git fetch origin", tt.required, tt.handoff} {
				if want != "" && !strings.Contains(provider.prompts[0], want) {
					t.Errorf("startup prompt\n Recv: %q\n Want substring %q", provider.prompts[0], want)
				}
			}
		})
	}
}

func TestIdentitySessionKeepsFactsUntilNonblankLivePrompt(t *testing.T) {
	provider := &identityPromptSession{}
	session := &identitySession{Session: provider, identity: `{"instance_id":"current-instance"}`}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, input := range []struct {
		ctx  context.Context
		text string
	}{{t.Context(), " \n"}, {ctx, "canceled prompt"}, {t.Context(), "live prompt"}} {
		if _, err := session.Prompt(input.ctx, input.text); err != nil {
			t.Fatal(err)
		}
	}
	if provider.prompts[0] != " \n" || provider.prompts[1] != "canceled prompt" ||
		!strings.Contains(provider.prompts[2], "current-instance") || !strings.HasSuffix(provider.prompts[2], "live prompt") {
		t.Fatalf("provider prompts: %+v", provider.prompts)
	}
}

func TestNativeMCPArgsUseSavedRunIdentity(t *testing.T) {
	config := NativeToolsConfig{Executable: "/opt/amux path/amux", Server: "https://gateway.example/path with space", APIKeyEnv: "AMUX_API_KEY", WorkPreferencesPath: "/saved/config/work-preferences.json"}
	goal := "release"
	run := storage.WorkerRun{Server: config.Server, Project: "project with space", Directory: "/saved checkout/worker", ConversationID: "conversation-id", Owner: agent.Origin{
		SessionID: "session-id", InstanceID: "new-instance-after-cas", Provider: "codex", OS: "darwin",
	}, Goal: &goal}
	want := []string{"--project", run.Project,
		"--directory", run.Directory,
		"--conversation", run.ConversationID, "--session", run.Owner.SessionID,
		"--instance", run.Owner.InstanceID, "--provider", run.Owner.Provider,
		"--os", run.Owner.OS, "--goal", goal}
	if got := nativeMCPArgs(run); !reflect.DeepEqual(got, want) {
		t.Fatalf("native MCP args = %#v, want %#v", got, want)
	}
}

func TestNativeMCPEnrolledLaunchOmitsCredentialArguments(t *testing.T) {
	config := NativeToolsConfig{Executable: "/opt/amux", Server: "https://gateway.example", EnrolledProfile: "/private/profile/local-client.json"}
	run := storage.WorkerRun{Server: config.Server, Project: "demo", Directory: "/checkout", ConversationID: "conversation", Owner: agent.Origin{SessionID: "session", InstanceID: "instance", Provider: "codex", OS: "linux"}}
	args := nativeMCPArgs(run)
	for _, arg := range args {
		if arg == "--api-key-env" {
			t.Fatalf("enrolled MCP args included bearer credential configuration: %#v", args)
		}
	}
	if containsPair(args, "--enrolled-profile", config.EnrolledProfile) {
		t.Fatalf("enrolled MCP args included manifest path: %#v", args)
	}
	if got := nativeMCPEnvVars(nativeMCPAPIKeyEnv(config)); len(got) != len(nativeMCPEnvVars("")) {
		t.Fatalf("enrolled MCP environment added a bearer variable: %#v", got)
	}
	for _, entry := range nativeProviderEnv([]string{"PATH=/bin", "CUSTOM_API_KEY=secret", "GATEWAY_API_KEY=default-secret", "AMUX_GATEWAY_KEY=legacy-secret"}, run, "CUSTOM_API_KEY", true) {
		if entry == "CUSTOM_API_KEY=secret" || entry == "GATEWAY_API_KEY=default-secret" || entry == "AMUX_GATEWAY_KEY=legacy-secret" {
			t.Fatalf("enrolled native provider inherited bearer credential: %#v", entry)
		}
	}
}

func containsPair(args []string, name, value string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == name && args[i+1] == value {
			return true
		}
	}
	return false
}

func TestNativeWorkPreferencesPathPinsConfiguredEnvironmentPath(t *testing.T) {
	clearUserConfigEnvironment(t)
	configured := filepath.Join(t.TempDir(), "configured-work-preferences.json")
	t.Setenv("AMUX_WORK_SUBMISSION_PREFERENCES", configured)
	got, err := nativeWorkPreferencesPath("")
	want, absErr := filepath.Abs(configured)
	if err != nil || absErr != nil || got != want {
		t.Fatalf("configured preference path = %q, %v; want %q", got, err, want)
	}
	override := filepath.Join(t.TempDir(), "explicit-work-preferences.json")
	got, err = nativeWorkPreferencesPath(override)
	want, absErr = filepath.Abs(override)
	if err != nil || absErr != nil || got != want {
		t.Fatalf("explicit preference override = %q, %v; want %q", got, err, want)
	}
}

func TestNativeWorkPreferencesPathFallsBackOnlyWithoutExplicitSettings(t *testing.T) {
	clearUserConfigEnvironment(t)
	t.Setenv("AMUX_WORK_SUBMISSION_PREFERENCES", " \t ")
	got, err := nativeWorkPreferencesPath(" \t ")
	if err != nil || got != "" {
		t.Fatalf("headless default path = %q, %v; want empty path without error", got, err)
	}
}

func clearUserConfigEnvironment(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Setenv("APPDATA", "")
		t.Setenv("USERPROFILE", "")
		return
	}
	t.Setenv("HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
}

func TestNativeMCPEnvVarsIncludeSavedIdentityGitAuthAndConfiguredAPIName(t *testing.T) {
	want := []string{
		"AMUX_AGENT_SESSION_ID", "AMUX_AGENT_INSTANCE_ID", "AMUX_AGENT_PROVIDER", "AMUX_AGENT_OS",
		"AMUX_AGENT_CONVERSATION_ID", "AMUX_AGENT_PROJECT", "AMUX_GATEWAY_PROJECT", "AMUX_GATEWAY_URL", "AMUX_GATEWAY_API_KEY_ENV",
		"AMUX_BUNDLED_DIR", "AMUX_DESKTOP_GUIDANCE", "HOME", "USERPROFILE",
		"GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN", "GH_HOST",
		"GIT_SSH", "GIT_SSH_COMMAND", "GIT_SSH_VARIANT", "GIT_ASKPASS", "SSH_AUTH_SOCK",
		"CUSTOM_API_KEY",
	}
	if got := nativeMCPEnvVars("CUSTOM_API_KEY"); !reflect.DeepEqual(got, want) {
		t.Fatalf("MCP env allowlist = %#v, want names %#v", got, want)
	}
	withDuplicate := nativeMCPEnvVars("GH_TOKEN")
	count := 0
	for _, name := range withDuplicate {
		if name == "GH_TOKEN" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("configured API env name was not deduplicated: %#v", withDuplicate)
	}
}

func TestNativeProviderEnvUsesSavedRunIdentityWithoutDuplicateOverrides(t *testing.T) {
	run := storage.WorkerRun{
		Directory: "/saved/canonical-checkout", Project: "saved-project", Server: "https://gateway.example", ConversationID: "saved-conversation",
		Owner: agent.Origin{SessionID: "saved-session", InstanceID: "saved-instance", Provider: "codex", OS: "linux"},
	}
	inherited := []string{
		"PATH=/usr/bin", "AMUX_AGENT_SESSION_ID=stale-session", "CUSTOM_API_KEY=secret-value",
		"AMUX_GATEWAY_URL=https://wrong.example", "AMUX_AGENT_SESSION_ID=duplicate-session",
		"AMUX_GATEWAY_API_KEY_ENV=WRONG_KEY", "UNRELATED_SETTING=preserved",
	}
	want := []string{
		"PATH=/usr/bin", "CUSTOM_API_KEY=secret-value", "UNRELATED_SETTING=preserved",
		"AMUX_AGENT_SESSION_ID=saved-session", "AMUX_AGENT_INSTANCE_ID=saved-instance",
		"AMUX_AGENT_PROVIDER=codex", "AMUX_AGENT_OS=linux", "AMUX_AGENT_CONVERSATION_ID=saved-conversation",
		"AMUX_AGENT_PROJECT=/saved/canonical-checkout",
		"AMUX_GATEWAY_PROJECT=saved-project", "AMUX_GATEWAY_URL=https://gateway.example",
		"AMUX_GATEWAY_API_KEY_ENV=CUSTOM_API_KEY",
	}
	if got := nativeProviderEnv(inherited, run, "CUSTOM_API_KEY", false); !reflect.DeepEqual(got, want) {
		t.Fatalf("provider environment did not deterministically override saved identity keys (got %d entries, want %d)", len(got), len(want))
	}
}

func TestNativeMCPArgsEncodeUnscopedGoalExplicitly(t *testing.T) {
	config := NativeToolsConfig{Server: "https://gateway.example", APIKeyEnv: "GATEWAY_API_KEY"}
	args := nativeMCPArgs(storage.WorkerRun{Server: config.Server})
	if len(args) < 2 || args[len(args)-2] != "--goal" || args[len(args)-1] != "" {
		t.Fatalf("unscoped goal was not explicit in MCP args: %#v", args)
	}
}

func TestValidEnvName(t *testing.T) {
	for _, name := range []string{"AMUX_API_KEY", "_TOKEN", "Key2"} {
		if !validEnvName(name) {
			t.Errorf("valid environment name %q rejected", name)
		}
	}
	for _, name := range []string{"", "2TOKEN", "AMUX-KEY", "AMUX=KEY", "AMUX\x00KEY"} {
		if validEnvName(name) {
			t.Errorf("invalid environment name %q accepted", name)
		}
	}
}

func TestNativeHandoffBindingUsesManagedRunAndDoesNotLeakToStandalone(t *testing.T) {
	run := storage.WorkerRun{ID: "managed-run", JournalPath: "/saved/workers.db"}
	args := strings.Join(nativeMCPArgs(run), " ")
	if !strings.Contains(args, "--worker-journal /saved/workers.db --worker-run managed-run") {
		t.Fatalf("managed MCP has no handoff binding: %s", args)
	}
	inherited := []string{HandoffJournalEnv + "=/stale/workers.db", HandoffRunEnv + "=stale"}
	env := strings.Join(nativeProviderEnv(inherited, run, "", true), "\n")
	if !strings.Contains(env, HandoffJournalEnv+"=/saved/workers.db") ||
		!strings.Contains(env, HandoffRunEnv+"=managed-run") || strings.Contains(env, "stale") {
		t.Fatalf("unexpected managed provider binding: %s", env)
	}
	run.Standalone = true
	if args := strings.Join(nativeMCPArgs(run), " "); strings.Contains(args, "--worker-journal") || strings.Contains(args, "--worker-run") {
		t.Fatalf("standalone MCP received a task handoff binding: %s", args)
	}
	if env := strings.Join(nativeProviderEnv(inherited, run, "", true), "\n"); strings.Contains(env, HandoffJournalEnv) || strings.Contains(env, HandoffRunEnv) {
		t.Fatalf("standalone provider received a task handoff binding: %s", env)
	}
}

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
	if err := submission.AddToolApproval(path, "git grep *"); err != nil {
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
	if err := submission.AddDirectoryToolApproval(path, root, "git log *"); err != nil {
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
	if err := submission.AddDirectoryToolApproval(path, other, "git log *"); err != nil {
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
