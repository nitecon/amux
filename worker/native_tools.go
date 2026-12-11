package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"

	"github.com/nitecon/amux/conversation"
	"github.com/nitecon/amux/identity/agent"
	"github.com/nitecon/amux/providers"
	"github.com/nitecon/amux/providers/process"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worksubmission"
	"github.com/nitecon/amux/worktrees"
)

// NativeToolsConfig identifies the amux MCP CLI and the credential variable
// that the child MCP process may inherit.
type NativeToolsConfig struct {
	Executable, Server, APIKeyEnv string
	EnrolledProfile               string
	WorkPreferencesPath           string
}

// OpenWithNativeTools returns an opener that registers one scoped amux MCP
// process for each saved worker run.
func OpenWithNativeTools(config NativeToolsConfig) Open {
	preferencesPath, preferencesErr := nativeWorkPreferencesPath(config.WorkPreferencesPath)
	config.WorkPreferencesPath = preferencesPath
	open := func(ctx context.Context, run storage.WorkerRun, sink conversation.Sink) (providers.Session, error) {
		if preferencesErr != nil {
			return nil, preferencesErr
		}
		if !filepath.IsAbs(config.Executable) {
			return nil, fmt.Errorf("amux MCP executable must be an absolute path")
		}
		info, err := os.Stat(config.Executable)
		if err != nil || info.IsDir() || runtime.GOOS != "windows" && info.Mode().Perm()&0111 == 0 {
			return nil, fmt.Errorf("amux MCP executable must be an existing executable file")
		}
		if config.Server == "" || config.Server != run.Server {
			return nil, fmt.Errorf("amux MCP server must match the saved worker gateway")
		}
		if config.EnrolledProfile == "" && !validEnvName(config.APIKeyEnv) {
			return nil, fmt.Errorf("amux MCP API key environment name must be valid")
		}
		if config.EnrolledProfile == "" {
			if _, ok := os.LookupEnv(config.APIKeyEnv); !ok {
				return nil, fmt.Errorf("amux MCP API key environment variable %q is not set", config.APIKeyEnv)
			}
		}
		args := nativeMCPArgs(run)
		env := nativeProviderEnv(os.Environ(), run, config.APIKeyEnv, config.EnrolledProfile != "")
		mcpEnv := nativeMCPEnvironment()
		if mcpEnv == nil {
			mcpEnv = make(map[string]string, 1)
		}
		mcpEnv[process.ManagedMCPEnv] = "1"
		provider, ok := providers.Lookup(run.Owner.Provider)
		if !ok {
			return nil, fmt.Errorf("provider %q is not implemented", run.Owner.Provider)
		}
		mcp := &process.MCPConfig{
			Command: config.Executable, Args: args, Env: mcpEnv, EnvVars: nativeMCPEnvVars(nativeMCPAPIKeyEnv(config)),
		}
		options := providers.StartOptions{
			Command: run.Command, Directory: run.Directory, ResumeID: run.NativeSessionID, Env: env, MCP: mcp,
		}
		// A task worktree keeps its index, objects and refs in the main
		// checkout. Committing and merging need exactly those directories
		// besides the worktree itself.
		if !run.Standalone {
			options.WritableDirectories = worktrees.New(run.Directory).TaskGitDirectories(ctx)
		}
		session, err := provider.Start(ctx, options, sink)
		if err != nil {
			return nil, err
		}
		host := agent.Current(run.Owner)
		identity, _ := json.Marshal(struct {
			agent.Origin
			Hostname string `json:"hostname"`
			Arch     string `json:"arch"`
		}{Origin: run.Owner, Hostname: host.Hostname, Arch: host.Arch})
		return &identitySession{Session: session, identity: string(identity)}, nil
	}
	return OpenWithToolApprovals(open, config.WorkPreferencesPath)
}

// toolApprovals is the one approval loop of a managed session. It answers a
// permission request that matches a built-in Amux rule or a rule the user
// saved with "Always allow", and forwards every other request to the user.
type toolApprovals struct {
	path      string
	directory string
	task      bool                             // The session works on a task, not a standalone conversation.
	scope     worksubmission.TaskApprovalScope // Without InCheckout, which each request decides.
	session   atomic.Pointer[providers.Session]
}

// rules returns the built-in rules and the saved rules for a request made in
// directory. A task worktree also uses the rules saved for its main checkout,
// so a rule outlives the task it was saved in. Saved rules that cannot be read
// approve nothing.
func (a *toolApprovals) rules(ctx context.Context, directory string) []string {
	session := worksubmission.ToolApprovalDirectory(conversation.Event{}, a.directory)
	scope := a.scope
	scope.InCheckout = a.task && directory != "" && directory == session
	rules := worksubmission.BuiltinToolApprovals(scope)
	saved, err := worksubmission.LoadDirectoryToolApprovals(a.path, directory)
	if main := worktrees.MainCheckout(ctx, directory); err == nil && directory != "" && main != directory {
		var inherited []string
		inherited, err = worksubmission.LoadDirectoryToolApprovals(a.path, main)
		saved = append(saved, inherited...)
	}
	if err != nil {
		return rules
	}
	return append(rules, saved...)
}

func (a *toolApprovals) sink(next conversation.Sink) conversation.Sink {
	return func(ctx context.Context, event conversation.Event) error {
		if event.Kind == "permission" && event.RequestID != "" {
			if session := a.session.Load(); session != nil {
				rules := a.rules(ctx, worksubmission.ToolApprovalDirectory(event, a.directory))
				if option := worksubmission.ToolApprovalOption(rules, event); option != "" &&
					(*session).ResolvePermission(ctx, event.RequestID, option) == nil {
					return nil
				}
			}
		}
		return next(ctx, event)
	}
}

// OpenWithToolApprovals applies saved global and exact-directory approval
// rules to any provider opener, including standalone local conversations.
func OpenWithToolApprovals(open Open, preferencesPath string) Open {
	path, pathErr := nativeWorkPreferencesPath(preferencesPath)
	return func(ctx context.Context, run storage.WorkerRun, sink conversation.Sink) (providers.Session, error) {
		if pathErr != nil {
			return nil, pathErr
		}
		approvals := &toolApprovals{path: path, directory: run.Directory, task: !run.Standalone, scope: worksubmission.TaskApprovalScope{
			ManagedWorktree:   !run.Standalone && worktrees.New(run.Directory).IsManagedWorktree(ctx),
			IntegrationTarget: run.IntegrationTarget, Provider: run.Owner.Provider,
		}}
		session, err := open(ctx, run, approvals.sink(sink))
		if err != nil {
			return nil, err
		}
		approvals.session.Store(&session)
		return session, nil
	}
}

type identitySession struct {
	providers.Session
	identity string
}

// Attach current execution and host facts to this provider process's first prompt.
func (s *identitySession) Prompt(ctx context.Context, text string) (string, error) {
	if s.identity != "" && ctx.Err() == nil && strings.TrimSpace(text) != "" {
		text = "[Current Amux worker identity]\n" + s.identity +
			"\nUse these execution values for task actions. Query the amux MCP agent_identity tool for registered agent details.\n\n" + text
		s.identity = ""
	}
	return s.Session.Prompt(ctx, text)
}

func nativeMCPEnvVars(apiKeyEnv string) []string {
	names := []string{
		"AMUX_AGENT_SESSION_ID", "AMUX_AGENT_INSTANCE_ID", "AMUX_AGENT_PROVIDER", "AMUX_AGENT_OS",
		"AMUX_AGENT_PROJECT", "AMUX_GATEWAY_PROJECT", "AMUX_GATEWAY_URL", "AMUX_GATEWAY_API_KEY_ENV",
		"AMUX_BUNDLED_DIR", "AMUX_DESKTOP_GUIDANCE", "HOME", "USERPROFILE",
		"GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN", "GH_HOST",
		"GIT_SSH", "GIT_SSH_COMMAND", "GIT_SSH_VARIANT", "GIT_ASKPASS", "SSH_AUTH_SOCK",
	}
	result := make([]string, 0, len(names)+1)
	seen := make(map[string]struct{}, len(names)+1)
	for _, name := range names {
		if _, exists := seen[name]; exists {
			continue
		}
		seen[name] = struct{}{}
		result = append(result, name)
	}
	if apiKeyEnv != "" {
		if _, exists := seen[apiKeyEnv]; !exists {
			result = append(result, apiKeyEnv)
		}
	}
	return result
}

func nativeProviderEnv(inherited []string, run storage.WorkerRun, apiKeyEnv string, enrolled bool) []string {
	identity := [][2]string{
		{"AMUX_AGENT_SESSION_ID", run.Owner.SessionID},
		{"AMUX_AGENT_INSTANCE_ID", run.Owner.InstanceID},
		{"AMUX_AGENT_PROVIDER", run.Owner.Provider},
		{"AMUX_AGENT_OS", run.Owner.OS},
		{"AMUX_AGENT_PROJECT", run.Directory},
		{"AMUX_GATEWAY_PROJECT", run.Project},
		{"AMUX_GATEWAY_URL", run.Server},
	}
	if !run.Standalone && run.JournalPath != "" {
		identity = append(identity, [2]string{HandoffJournalEnv, run.JournalPath}, [2]string{HandoffRunEnv, run.ID})
	}
	if apiKeyEnv != "" && !enrolled {
		identity = append(identity, [2]string{"AMUX_GATEWAY_API_KEY_ENV", apiKeyEnv})
	}
	overridden := make(map[string]struct{}, len(identity))
	for _, entry := range identity {
		overridden[entry[0]] = struct{}{}
	}
	overridden[HandoffJournalEnv] = struct{}{}
	overridden[HandoffRunEnv] = struct{}{}
	if enrolled {
		overridden["AMUX_GATEWAY_API_KEY_ENV"] = struct{}{}
		overridden["GATEWAY_API_KEY"] = struct{}{}
		overridden["AMUX_GATEWAY_KEY"] = struct{}{}
	}
	result := make([]string, 0, len(inherited)+len(identity))
	for _, entry := range inherited {
		name, _, ok := strings.Cut(entry, "=")
		if enrolled && (name == apiKeyEnv || name == "GATEWAY_API_KEY" || name == "AMUX_GATEWAY_KEY") {
			continue
		}
		if _, replace := overridden[name]; ok && !replace {
			result = append(result, entry)
		}
	}
	for _, entry := range identity {
		result = append(result, entry[0]+"="+entry[1])
	}
	return result
}

func nativeMCPAPIKeyEnv(config NativeToolsConfig) string {
	if config.EnrolledProfile != "" {
		return ""
	}
	return config.APIKeyEnv
}

func nativeWorkPreferencesPath(configured string) (string, error) {
	return worksubmission.OptionalPreferencesPath(configured, os.Getenv("AMUX_WORK_SUBMISSION_PREFERENCES"))
}

func validEnvName(name string) bool {
	if name == "" || !(name[0] == '_' || name[0] >= 'A' && name[0] <= 'Z' || name[0] >= 'a' && name[0] <= 'z') {
		return false
	}
	for i := 1; i < len(name); i++ {
		c := name[i]
		if c != '_' && !(c >= 'A' && c <= 'Z') && !(c >= 'a' && c <= 'z') && !(c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

func nativeMCPArgs(run storage.WorkerRun) []string {
	goal := ""
	if run.Goal != nil {
		goal = *run.Goal
	}
	args := []string{"--project", run.Project,
		"--directory", run.Directory, "--conversation", run.ConversationID,
		"--session", run.Owner.SessionID, "--instance", run.Owner.InstanceID,
		"--provider", run.Owner.Provider, "--os", run.Owner.OS}
	if run.Standalone {
		args = append(args, "--standalone")
	} else if run.JournalPath != "" {
		args = append(args, "--worker-journal", run.JournalPath, "--worker-run", run.ID)
	}
	return append(args, "--goal", goal)
}
