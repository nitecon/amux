// Package startup builds the source-compatible physical startup context.
package startup

import (
	"context"
	"path/filepath"

	"github.com/nitecon/amux/worktrees"
)

const (
	SessionGuidance  = "[Amux session guidance] Use the configured amux MCP server for task tracking. Use task_get to read the assignment, task_comment to report progress, and task_agents and task_reassign for a handoff. Associate substantive untracked work with a fitting task. Read task details/comments and platform requirements. Claim queued implementation work with task_claim before starting; for follow-ups on user_review or closed work, do not claim, reopen, or change status. Use task_get to inspect the current task and task_comment to reply on its existing thread; a human can resume review work or create a new task when more implementation is needed. Respect another execution's ownership. Read the proposed parent before creating scoped subtasks with task_create and parent. Create a root only with task_create using root_reason user-directed or principle and a specification recording the explicit request or concrete core-principle finding, evidence and acceptance criteria; otherwise ask the user to create it. Reviews and cross-project handoffs require fitting parents. Keep cross-project implementation in a delegated task under the source parent. Submit code with submit_work, providing task_id, message, and paths containing every changed file; it commits and publishes or opens a pull request according to configured work-submission settings. Do not commit or push task work directly or add attribution lines. Check whether the project has CI this machine can see, such as GitHub Actions workflows in the checkout or runs visible through gh. With visible CI, the task is complete only after a clean handoff: the submitted work is reviewed and its CI run is green before it merges to main. With no visible CI, treat the project as offline: run its tests if it has any, merge to main once the work is complete, and close the task. Asking the user is the last resort. Never ask for something you can do or decide yourself, or that the agents on the project can settle between them. When unsure or blocked, first discuss it with the other agents on the project through task comments and project messages. If you cannot complete the task, hand it to another agent with task_agents and task_reassign. Only after no agent on the project can do or decide it, ask with task_ask (not only a comment or conversation reply), say what was tried, and wait for the answer on the task. Use task tool responses directly rather than parsing command output. Do not use native todo/plan tools; subagent and background tools remain available."
	CodeToolsHint    = " Explore with the code_symbols and code_symbol MCP tools before code_read; use doc_outline then doc_section for Markdown."
	CodeSearchHint   = " Use the code_search MCP tool to search the checkout."
	MemoryToolsHint  = " Look up more memory with the memory_search MCP tool, or memory_context for a short digest on a topic, and read a full record with memory_get; memory_store saves durable lessons and memory_update revises an inspected match. Search before adding; skip routine progress and source-recoverable facts."
	MessageToolsHint = " Use project_message_* and project_messages_* tools for authorized project communication; the session supplies their project and identity."
)

// Tools identifies the capabilities registered for a session.
type Tools struct {
	Code     bool
	Search   bool
	Memory   bool
	Messages bool
}

func Context(tools Tools, memories string) string {
	return contextWithHints(SessionGuidance, tools, memories)
}

// ContextForCheckout adds checkout-specific instructions for a marked
// Amux-managed task worktree.
func ContextForCheckout(project string, tools Tools, memories string) string {
	return contextWithHints(SessionGuidance, tools, memories) + CheckoutInstruction(project)
}

// CheckoutInstruction returns guidance only for a recognized managed task worktree.
func CheckoutInstruction(project string) string {
	if managedTaskWorktree(project) {
		return "\nYou are already in this task’s worktree. Work in this checkout and use its existing task branch. Do not create another worktree."
	}
	return ""
}

func managedTaskWorktree(project string) bool {
	return worktrees.New(filepath.Clean(project)).IsManagedWorktree(context.Background())
}

func LocalConversationContext(tools Tools, memories string) string {
	const guidance = "[Amux session guidance] Local conversations can inspect tasks with task_list and task_get, report progress with task_comment, create scoped work with task_create, and delegate cross-project work with task_delegate. Read task details, comments, and platform requirements before acting. Read the proposed parent before creating or delegating work. Root exceptions require root_reason (user-directed or principle) and a specification recording the request or finding, evidence, and acceptance criteria. Use a task worker for claiming tasks, completing them, and publishing code."
	return contextWithHints(guidance, tools, memories)
}

// UnboundContext describes only tools available without a task session.
func UnboundContext(tools Tools) string {
	return contextWithHints("[Amux session guidance] Explore the selected checkout with the available tools.", tools, "")
}

func contextWithHints(hints string, tools Tools, memories string) string {
	if tools.Code {
		hints += CodeToolsHint
	}
	if tools.Search {
		hints += CodeSearchHint
	}
	if tools.Memory {
		hints += MemoryToolsHint
	}
	if tools.Messages {
		hints += MessageToolsHint
	}
	return hints + "\n" + memories
}
