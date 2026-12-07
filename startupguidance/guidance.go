// Package startupguidance builds the source-compatible physical startup context.
package startupguidance

import (
	"context"
	"path/filepath"

	"github.com/nitecon/amux/worktrees"
)

const (
	SessionGuidance  = "[Amux session guidance] Use the configured amux MCP server for task tracking. Use task_get to read the assignment, task_comment to report progress, and task_agents and task_reassign for a handoff. Associate substantive untracked work with a fitting task. Read task details/comments and platform requirements, then claim before starting; respect another execution's ownership. Read the proposed parent before creating scoped subtasks. Root exceptions use --root-reason user-directed or principle with a specification recording the explicit request or concrete core-principle finding, evidence and acceptance criteria; otherwise ask the user to create the root. Reviews and cross-project handoffs require fitting parents. Keep cross-project implementation in a delegated task under the source parent. Finish code with amux submit-work, listing every changed file; never commit or push task work directly or add attribution lines. When you need a user decision to continue, ask with task_ask (not only a comment or conversation reply) and wait for the answer on the task. Read normal task text; do not parse it with --json or scripts. Do not use native todo/plan tools; subagent and background tools remain available."
	CodeToolsHint    = " Explore with amux code_symbols and code_symbol before code_read; use doc_outline then doc_section for Markdown."
	CodeSearchHint   = " Use amux code_search to search the checkout."
	MemoryToolsHint  = " Recall with amux memory_search and memory_get; memory_store saves durable lessons and memory_update revises an inspected match. Search before adding; skip routine progress and source-recoverable facts."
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
