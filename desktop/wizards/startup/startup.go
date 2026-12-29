// Package startup builds the source-compatible physical startup context.
package startup

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/nitecon/amux/worktrees"
)

const (
	sessionGuidanceHeader = "[Amux session guidance]"
	SessionGuidance       = sessionGuidanceHeader + " Use the configured amux MCP server for task tracking. Use task_get to read the assignment, task_comment to report progress, and task_agents and task_reassign for a handoff. Associate substantive untracked work with a fitting task. Read task details/comments and platform requirements. Claim queued implementation work with task_claim before starting; for follow-ups on user_review or closed work, do not claim or change status. Use task_get to inspect the current task and task_comment to reply on its existing thread. You may comment with task_comment on any task of this project, including one another agent works on; the comment is delivered to that agent. To send a finished task back to its agent because of a problem it must fix, use task_comment with reopen set to true; a human can also resume review work. Respect another execution's ownership. Read the proposed parent before creating scoped subtasks with task_create and parent. Create a root only with task_create using root_reason user-directed or principle and a specification recording the explicit request or concrete core-principle finding, evidence and acceptance criteria; otherwise ask the user to create it. Reviews and cross-project handoffs require fitting parents. Keep cross-project implementation in a delegated task under the source parent. When the work changes files, commit it yourself without attribution lines, bring it onto the latest default branch of the project and push it. Check whether the project has CI this machine can see, such as GitHub Actions workflows in the checkout or runs visible through gh. With visible CI, call task_ci_wait before you block on the run so amux pauses stalled-work nudges and automatic reassignment while you stay connected and the wait is active, wait for the run on your pushed commit and fix the work until it is green. With no visible CI, treat the project as offline and run its tests if it has any. Then finish the task with complete_work and the full hash of the pushed commit. The task stays in progress until then; for a task that changed no files use task_done with changeset null. Asking the user is the last resort. Never ask for something you can do or decide yourself, or that the agents on the project can settle between them. When unsure or blocked, first discuss it with the other agents on the project through task comments and project messages. If you cannot complete the task, hand it to another agent with task_agents and task_reassign. Only after no agent on the project can do or decide it, ask with task_ask (not only a comment or conversation reply), say what was tried, and wait for the answer on the task. Use task tool responses directly rather than parsing command output. Do not use native todo/plan tools; subagent and background tools remain available."
	MemoryToolsHint       = " Save durable lessons with memory_store and revise an inspected match with memory_update. Search before adding; skip routine progress and source-recoverable facts."
	MessageToolsHint      = " Use project_message_* and project_messages_* tools for authorized project communication; the session supplies their project and identity."
)

// Tools identifies the capabilities registered for a session.
type Tools struct {
	Code     bool
	Search   bool
	Files    bool
	Memory   bool
	Patterns bool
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
		instruction := "\nYou are already in this task’s worktree. Work in this checkout and use its existing task branch. Do not create another worktree."
		if note := worktrees.New(filepath.Clean(project)).CheckoutNote(context.Background()); note != "" {
			instruction += " Amux could not bring this worktree to the expected state: " + note + ". Inspect it with Git first, keep work that belongs to this task, resolve the state yourself and then continue with the task."
		}
		return instruction
	}
	return ""
}

func managedTaskWorktree(project string) bool {
	return worktrees.New(filepath.Clean(project)).IsManagedWorktree(context.Background())
}

func LocalConversationContext(tools Tools, memories string) string {
	const guidance = "[Amux session guidance] Local conversations can inspect tasks with task_list and task_get, comment on any task of the project with task_comment (the comment is delivered to the agent working on it; reopen set to true sends a finished task back to its agent to fix a problem), create scoped work with task_create, and delegate cross-project work with task_delegate. Read task details, comments, and platform requirements before acting. Read the proposed parent before creating or delegating work. Root exceptions require root_reason (user-directed or principle) and a specification recording the request or finding, evidence, and acceptance criteria. Use a task worker for claiming tasks, completing them, and publishing code."
	return contextWithHints(guidance, tools, memories)
}

// UnboundContext describes only tools available without a task session.
func UnboundContext(tools Tools) string {
	return contextWithHints("[Amux session guidance] Explore the selected checkout with the available tools.", tools, "")
}

func contextWithHints(hints string, tools Tools, memories string) string {
	if tools.Memory {
		hints += MemoryToolsHint
	}
	if tools.Messages {
		hints += MessageToolsHint
	}
	if block := toolsFirstGuidance(tools); block != "" {
		if body, ok := strings.CutPrefix(hints, sessionGuidanceHeader+" "); ok {
			hints = sessionGuidanceHeader + "\n" + block + "\n\n" + body
		} else {
			hints = block + "\n\n" + hints
		}
	}
	return hints + "\n" + memories
}

func toolsFirstGuidance(tools Tools) string {
	var bullets []string
	switch {
	case tools.Code && tools.Search:
		bullets = append(bullets, "- Explore code before reading entire files: use code_search, code_symbols, and code_symbol; use code_read for specific files or line ranges.")
	case tools.Code:
		bullets = append(bullets, "- Explore code before reading entire files: use code_symbols and code_symbol; use code_read for specific files or line ranges.")
	case tools.Search:
		bullets = append(bullets, "- Explore code with code_search.")
	}
	if tools.Files {
		bullets = append(bullets, "- Search and edit files with grep, sed, and file_ops. Preview substitutions before applying writes.")
	}
	if tools.Code {
		bullets = append(bullets, "- Read Markdown documentation with doc_outline, then doc_section for the relevant headings.")
	}
	switch {
	case tools.Memory && tools.Patterns:
		bullets = append(bullets, "- Consult existing knowledge with memory_context, memory_search, and memory_get; use memory_okf_list for OKF documents and pattern_search for established patterns.")
	case tools.Memory:
		bullets = append(bullets, "- Consult existing knowledge with memory_context, memory_search, and memory_get; use memory_okf_list for OKF documents.")
	case tools.Patterns:
		bullets = append(bullets, "- Consult established patterns with pattern_search.")
	}
	if len(bullets) == 0 {
		return ""
	}
	lines := make([]string, 0, len(bullets)+2)
	lines = append(lines, "- Use Amux MCP tools first for project file operations. Use shell commands only when the built-in tools cannot perform the required operation.")
	lines = append(lines, bullets...)
	lines = append(lines, "- Keep shell use focused on builds, tests, Git, and operations unsupported by Amux MCP.")
	return strings.Join(lines, "\n")
}
