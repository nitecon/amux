package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/google/uuid"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/identity/agent"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/providers/process"
	"github.com/nitecon/amux/startupguidance"
	"github.com/nitecon/amux/storage"
	checkouttools "github.com/nitecon/amux/tools"
	"github.com/nitecon/amux/worker"
	"github.com/nitecon/amux/worksubmission"
)

// Binding identifies the worker session served by this MCP process.
type Binding struct {
	Native         bool
	Standalone     bool
	Project        string
	ConversationID string
	Origin         agent.Origin
	Goal           *string
	Directory      *string
	JournalPath    string
	RunID          string
}

// Start serves the bound session over the official MCP transport.
func Start(ctx context.Context, transport sdk.Transport, binding Binding) error {
	workingDirectory := ""
	if binding.Directory != nil {
		if *binding.Directory == "" {
			return fmt.Errorf("--directory must name an existing directory")
		}
		checkout, err := projectid.FromParts(*binding.Directory, "")
		if err != nil {
			return fmt.Errorf("--directory must name an existing directory: %w", err)
		}
		workingDirectory = checkout.Directory
	} else if !binding.Native && os.Getenv(process.ManagedMCPEnv) != "1" {
		var err error
		workingDirectory, err = os.Getwd()
		if err != nil {
			return err
		}
	}
	var (
		client       *gatewayclient.Client
		id           uuid.UUID
		origin       agent.Origin
		selectedGoal *string
	)
	if binding.Native {
		if binding.Project == "" || binding.ConversationID == "" || binding.Origin.SessionID == "" || binding.Origin.InstanceID == "" || binding.Origin.Provider == "" || binding.Origin.OS == "" {
			return fmt.Errorf("native MCP requires gateway configuration and a complete project, conversation, and agent binding")
		}
		var err error
		id, err = uuid.Parse(binding.ConversationID)
		if err != nil || id == uuid.Nil {
			return fmt.Errorf("MCP requires a nonzero conversation UUID")
		}
		if binding.Goal != nil {
			normalized, err := storage.NormalizeTaskGoal(binding.Goal)
			if err != nil {
				return err
			}
			value := ""
			if normalized != nil {
				value = *normalized
			}
			selectedGoal = &value
		}
		normalized, err := agent.NormalizeOrigin(&binding.Origin)
		if err != nil {
			return err
		}
		origin = *normalized
	}
	var settings config.Client
	if binding.Native {
		path, err := config.DefaultClientPath()
		if err != nil {
			return err
		}
		if err := config.LoadClient(path); err != nil {
			return fmt.Errorf("load MCP client connectivity: %w", err)
		}
		settings = config.Get()
		client, _, err = gatewayclient.NewForProfile(settings.GatewayEndpoint, settings.EnrolledProfile, os.Getenv(settings.APIKeyEnv))
		if err != nil {
			return err
		}
	}
	directory := workingDirectory
	// MCP initialization and local bundled tools must work without a live
	// gateway. Server-backed calls still carry the bound conversation and actor,
	// and the gateway validates ownership when those calls are made.
	workerBinding := worker.HandoffBinding{Project: binding.Project, ConversationID: id.String(), Directory: workingDirectory,
		Owner: origin, JournalPath: binding.JournalPath, RunID: binding.RunID}
	catalog := mcpTools(ctx, client, workerBinding, directory, settings.WorkPreferences, selectedGoal, binding.Standalone)
	server := sdk.NewServer(&sdk.Implementation{Name: "amux", Version: "1.0.0"}, &sdk.ServerOptions{Instructions: catalog.instructions})
	for _, tool := range catalog.tools {
		sdk.AddTool(server, &sdk.Tool{Name: tool.Name, Description: tool.Description, InputSchema: tool.InputSchema}, func(ctx context.Context, req *sdk.CallToolRequest, _ map[string]json.RawMessage) (*sdk.CallToolResult, any, error) {
			// Dispatch the original bytes so schema validation cannot rewrite
			// numeric arguments. Tool adapters retain their existing defaults.
			args := req.Params.Arguments
			if len(args) == 0 {
				args = json.RawMessage(`{}`)
			}
			result, err := catalog.call(ctx, tool.Name, args)
			output := &sdk.CallToolResult{IsError: result.IsError, Content: make([]sdk.Content, 0, len(result.Content))}
			for _, item := range result.Content {
				output.Content = append(output.Content, &sdk.TextContent{Text: item.Text})
			}
			if err != nil {
				output.SetError(err)
			}
			return output, nil, nil
		})
	}
	err := server.Run(ctx, transport)
	if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
		return nil
	}
	return err
}

type toolCatalog struct {
	tools        []storage.TaskTool
	instructions string
	call         func(context.Context, string, json.RawMessage) (storage.ToolResult, error)
}

func mcpTools(ctx context.Context, client *gatewayclient.Client, binding worker.HandoffBinding, directory, workPreferences string, selectedGoal *string, standalone bool) toolCatalog {
	project, conversationID, origin := binding.Project, binding.ConversationID, binding.Owner
	nativeRequested := client != nil
	var indexGateway checkouttools.IndexGateway
	if client != nil {
		indexGateway = client
	}
	executable, err := os.Executable()
	if err != nil {
		executable = ""
	}
	runner := bundledToolRunner{Executable: executable, OverrideDirectory: os.Getenv("AMUX_BUNDLED_DIR"), Directory: binding.Directory}
	configuredWorkPreferences := os.Getenv("AMUX_WORK_SUBMISSION_PREFERENCES")
	taskTools := gateway.AgentTaskTools()
	if standalone {
		taskTools = gateway.StandaloneConversationTaskTools()
	}
	tools := make([]storage.TaskTool, 0, len(bundledToolCatalog)+len(filesystemTools)+len(gateway.AgentTaskTools())+len(taskRoutingMCPTools)+1)
	if nativeRequested {
		tools = append(tools, taskTools...)
		tools = append(tools, projectMessageMCPTools...)
		tools = append(tools, artifactMCPTools...)
		tools = append(tools, designReviewMCPTools...)
		tools = append(tools, specMCPTools...)
		tools = append(tools, remotePatternTools...)
		tools = append(tools, skillSyncTools...)
		if !standalone {
			tools = append(tools, submitWorkMCPTool())
		}
		for _, tool := range taskRoutingMCPTools {
			if standalone && tool.Name == "task_reassign" {
				continue
			}
			tools = append(tools, tool)
		}
	}
	tools = append(tools, indexedQueryTools...)
	tools = append(tools, knowledgeRefsTool, memoryProjectsTool, memoryForgetQueryTool)
	for _, spec := range memoryExtraSpecs {
		tools = append(tools, bundledToolDefinition(spec))
	}
	for _, spec := range bundledToolCatalog {
		if isCheckoutTool(spec.Name) || spec.Name == "code_search" || spec.Name == "knowledge_get" || spec.Name == "knowledge_graph" || isNativeMemoryTool(spec.Name) {
			if spec.Name == "code_symbol" && !nativeRequested {
				spec.Description = "Extract a symbol's source by name in the selected checkout; file is optional."
				spec.Args = append([]bundledArg(nil), spec.Args...)
				for i := range spec.Args {
					if spec.Args[i].Name == "file" {
						spec.Args[i].Description = "Optional file to search directly"
					}
				}
			}
			tool := bundledToolDefinition(spec)
			if spec.Name == "memory_search" {
				tool.Description = "Search authorized gateway memories by meaning and keywords, ranking the bound project above global guidance and other-project prior art."
				if !nativeRequested {
					tool.Description = "Search authorized gateway memories after resolving the checkout's project, ranking it above global guidance and other-project prior art."
				}
			}
			if spec.Name == "code_search" {
				tool.Description = "Search the selected checkout for symbols (default), files, current knowledge, or all three through native tools."
			}
			if spec.Name == "knowledge_graph" {
				tool.Description = "Traverse current authored, imported, synthesized and code knowledge in the selected checkout."
			}
			tools = append(tools, tool)
		}
	}
	tools = append(tools, filesystemTools...)
	tools = append(tools, findFilesTool)
	tools = append(tools, textTools...)
	tools = append(tools, memoryOKFValidateTool)
	var instructions string
	if nativeRequested || os.Getenv(process.ManagedMCPEnv) == "1" {
		instructions = mcpStartupInstructionsFor(ctx, origin.Provider, os.Getenv("AMUX_AGENT_PROVIDER"), runner, standalone, tools, client, project)
		if !nativeRequested && instructions != "" {
			instructions = startupguidance.UnboundContext(mcpStartupCapabilities(tools)) + startupguidance.CheckoutInstruction(runner.workingDirectory())
		}
	} else {
		directory := runner.workingDirectory()
		memories := ""
		recallCtx, cancel := context.WithTimeout(ctx, memory.RecallBudget)
		if gateway, project, err := unboundMemoryGateway(recallCtx, directory); err == nil {
			memories = memory.StartupRecall(recallCtx, gateway, project)
		}
		cancel()
		instructions = startupguidance.UnboundContext(mcpStartupCapabilities(tools)) + memories + startupguidance.CheckoutInstruction(directory)
	}
	return toolCatalog{tools: tools, instructions: instructions, call: func(callCtx context.Context, name string, args json.RawMessage) (storage.ToolResult, error) {
		if isNativeMemoryTool(name) || isMemoryExtra(name) || name == "memory_projects" {
			memoryClient, memoryProject := client, project
			if !nativeRequested {
				var err error
				if name == "memory_projects" || unboundGlobalMemoryCall(name, args) {
					memoryClient, err = unboundMemoryClient(callCtx)
					if name != "memory_projects" {
						memoryProject = memory.GlobalScopeIdent
					}
				} else {
					memoryClient, memoryProject, err = unboundMemoryGateway(callCtx, runner.workingDirectory())
				}
				if err != nil {
					return bundledToolError(err.Error()), nil
				}
			}
			if name == "memory_projects" {
				return callMemoryProjects(callCtx, memoryClient, memoryProject, args), nil
			}
			if isMemoryExtra(name) {
				return callMemoryExtra(callCtx, memoryClient, memoryProject, name, args), nil
			}
			provider := origin.Provider
			if provider == "" {
				provider = os.Getenv("AMUX_AGENT_PROVIDER")
			}
			return callNativeMemory(callCtx, memoryClient, memoryProject, provider, name, args), nil
		}
		if name == "knowledge_refs" {
			return callCodeRefs(callCtx, indexGateway, project, runner.workingDirectory(), args), nil
		}
		if name == memoryOKFValidateTool.Name {
			return callMemoryOKFValidate(callCtx, args), nil
		}
		if name == "find_files" || name == "build_index" || name == "search_symbols" {
			return callIndexQuery(callCtx, indexGateway, project, runner.workingDirectory(), name, args), nil
		}
		if name == "grep" || name == "sed" {
			return callTextTool(callCtx, indexGateway, project, runner.workingDirectory(), name, args), nil
		}
		if isFilesystemTool(name) {
			return callFilesystemTool(callCtx, runner.workingDirectory(), name, args), nil
		}
		if name == "knowledge_get" || name == "knowledge_graph" {
			for _, spec := range bundledToolCatalog {
				if spec.Name == name {
					return callNativeKnowledge(callCtx, indexGateway, project, runner.workingDirectory(), spec, args), nil
				}
			}
		}
		if name == "code_search" {
			for _, spec := range bundledToolCatalog {
				if spec.Name == name {
					return callCodeSearch(callCtx, indexGateway, project, runner, spec, args)
				}
			}
		}
		if isCheckoutTool(name) {
			for _, spec := range bundledToolCatalog {
				if spec.Name == name {
					if name == "code_read" || name == "doc_outline" || name == "doc_section" {
						values, err := toolArguments(spec, args)
						if err != nil {
							return bundledToolError(err.Error()), nil
						}
						if !checkouttools.CheckoutTargetExists(runner.workingDirectory(), values["file"]) {
							return callNativeKnowledgeDocument(callCtx, indexGateway, project, runner.workingDirectory(), spec, args), nil
						}
					}
					return callCheckoutTool(callCtx, indexGateway, project, runner.workingDirectory(), spec, args), nil
				}
			}
		}
		if name == "submit_work" && nativeRequested && !standalone {
			preferencesPath, err := worksubmission.OptionalPreferencesPath(workPreferences, configuredWorkPreferences)
			if err != nil {
				return storage.ToolResult{Content: []storage.ToolText{{Type: "text", Text: err.Error()}}, IsError: true}, nil
			}
			return callSubmitWorkMCP(callCtx, client, project, conversationID, directory, origin, selectedGoal, preferencesPath, args)
		}
		if nativeRequested {
			if isSkillSyncTool(name) {
				return callSkillSync(callCtx, client, runner.workingDirectory(), name, args), nil
			}
			if isRemotePatternTool(name) {
				return callRemotePattern(callCtx, client, binding, name, args), nil
			}
			if isDesignReviewMCP(name) {
				return callDesignReviewMCP(callCtx, client, binding, name, args), nil
			}
			if isSpecMCP(name) {
				return callSpecMCP(callCtx, client, binding, name, args), nil
			}
			if isArtifactMCP(name) {
				return callArtifactMCP(callCtx, client, binding, name, args), nil
			}
			if isProjectMessageMCP(name) {
				return callProjectMessageMCP(callCtx, client, binding, name, args), nil
			}
			if name == "agent_identity" || name == "task_agents" || (!standalone && name == "task_reassign") {
				return callTaskRoutingMCP(callCtx, client, binding, name, args), nil
			}
			for _, tool := range taskTools {
				if name != tool.Name {
					continue
				}
				if name == "task_finish_review" {
					var verdict struct {
						ID string `json:"id"`
					}
					if json.Unmarshal(args, &verdict) == nil && verdict.ID != "" {
						if err := worksubmission.VerifyTaskReview(callCtx, client, project, verdict.ID, directory); err != nil {
							return storage.ToolResult{Content: []storage.ToolText{{Type: "text", Text: err.Error()}}, IsError: true}, nil
						}
					}
				}
				if name == "task_delegate" {
					if err := client.RequireTaskHierarchy(callCtx); err != nil {
						return storage.ToolResult{Content: []storage.ToolText{{Type: "text", Text: err.Error()}}, IsError: true}, nil
					}
				}
				return client.CallTaskToolWithGoal(callCtx, project, conversationID, origin, selectedGoal, name, args)
			}
		}
		return bundledToolError("unknown tool: " + name), nil
	}}
}

func mcpStartupInstructionsFor(ctx context.Context, explicitProvider, environmentProvider string, runner bundledToolRunner, localConversation bool, tools []storage.TaskTool, recall memory.RetrievalTransport, project string) string {
	provider := explicitProvider
	if provider == "" {
		provider = environmentProvider
	}
	if provider == "codex" {
		return ""
	}
	if _, supplied := os.LookupEnv("AMUX_DESKTOP_GUIDANCE"); supplied {
		return ""
	}
	if os.Getenv(process.ManagedMCPEnv) == "1" {
		recall = nil
	}
	return nativeMCPStartupInstructions(ctx, runner, localConversation, tools, recall, project)
}

func nativeMCPStartupInstructions(ctx context.Context, runner bundledToolRunner, localConversation bool, tools []storage.TaskTool, recall memory.RetrievalTransport, project string) string {
	memories := memory.StartupRecall(ctx, recall, project)
	capabilities := mcpStartupCapabilities(tools)
	if localConversation {
		return startupguidance.LocalConversationContext(capabilities, memories) + startupguidance.CheckoutInstruction(runner.workingDirectory())
	}
	return startupguidance.ContextForCheckout(runner.workingDirectory(), capabilities, memories)
}

func mcpStartupCapabilities(tools []storage.TaskTool) startupguidance.Tools {
	capabilities := startupguidance.Tools{}
	memoryTools := 0
	for _, tool := range tools {
		capabilities.Code = capabilities.Code || tool.Name == "code_symbols"
		capabilities.Search = capabilities.Search || tool.Name == "code_search"
		switch tool.Name {
		case "memory_search", "memory_get", "memory_store", "memory_update":
			memoryTools++
		}
		capabilities.Messages = capabilities.Messages || tool.Name == "project_message_send"
	}
	capabilities.Memory = memoryTools == 4
	return capabilities
}
