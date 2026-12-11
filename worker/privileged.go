package worker

import (
	"encoding/json"
	"regexp"

	"github.com/nitecon/amux/conversation"
	"github.com/nitecon/amux/worksubmission"
)

// privilegedRule is the only command shape approved without the user for a
// project with privileged execution: one non-interactive sudo command. Shared
// rule matching already refuses chained, piped, redirected or expanded commands.
const privilegedRule = "sudo -n *"

const privilegedGuidance = "\nPrivileged execution is enabled for this project on this host. Run each privileged command as its own shell call of the form `sudo -n COMMAND`, with no pipes, redirection, chaining or variable expansion, and request escalation for it when a sandbox blocks it. Amux approves that form automatically and never supplies a password; a refusal from sudo is the host's sudoers policy."

// codexShell matches the wrapper Codex puts around a command, for the system
// shells only, when the quoting holds exactly one literal command.
var codexShell = regexp.MustCompile(`^(?:/usr)?/bin/(?:ba|da|z)?sh -l?c (?:'([^']*)'|"([^"\\]*)")$`)

// privilegedCommand returns the shell command a permission request would run,
// or "" unless it is a Claude Bash call or a Codex command execution. Requests
// from other tools and providers are never approved as privileged.
func privilegedCommand(provider string, event conversation.Event) string {
	var data struct {
		ToolName string `json:"tool_name"`
		Input    struct {
			Command string `json:"command"`
		} `json:"input"`
		Kind    string `json:"kind"`
		Command string `json:"command"`
	}
	if event.Kind != "permission" || json.Unmarshal(event.Data, &data) != nil {
		return ""
	}
	switch provider {
	case "claude":
		if data.ToolName == "Bash" {
			return data.Input.Command
		}
	case "codex":
		if data.Kind != "command" {
			return ""
		}
		if wrapped := codexShell.FindStringSubmatch(data.Command); wrapped != nil {
			return wrapped[1] + wrapped[2]
		}
		return data.Command
	}
	return ""
}

// privilegedOption returns the allow-once option for a permission request that
// runs one non-interactive sudo command, or "" when the user must decide.
func privilegedOption(provider string, event conversation.Event) string {
	if !worksubmission.MatchToolApproval([]string{privilegedRule}, privilegedCommand(provider, event)) {
		return ""
	}
	for _, option := range event.Options {
		if option.Kind == "allow_once" {
			return option.ID
		}
	}
	return ""
}
