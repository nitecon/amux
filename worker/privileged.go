package worker

import (
	"regexp"

	"github.com/nitecon/amux/conversation"
	"github.com/nitecon/amux/worksubmission"
)

// privilegedRule is the only command shape approved without the user for a
// project with privileged execution: one non-interactive sudo command. Shared
// rule matching already refuses chained, piped, redirected or expanded commands.
const privilegedRule = "sudo -n *"

const privilegedGuidance = "\nPrivileged execution is enabled for this project on this host. Run each privileged command as its own shell call of the form `sudo -n COMMAND`, with no pipes, redirection, chaining or variable expansion, and request escalation for it when a sandbox blocks it. Amux approves that form automatically and never supplies a password; a refusal from sudo is the host's sudoers policy."

// shellWrapper matches a provider's `/bin/bash -lc 'COMMAND'` form when the
// quoting holds exactly one literal command.
var shellWrapper = regexp.MustCompile(`^(?:/\S*/)?(?:ba|da|z)?sh -l?c (?:'([^']*)'|"([^"\\]*)")$`)

// privilegedOption returns the allow-once option for a permission request that
// runs one non-interactive sudo command, or "" when the user must decide.
func privilegedOption(event conversation.Event) string {
	subject := worksubmission.ToolApprovalSubject(event)
	if wrapped := shellWrapper.FindStringSubmatch(subject); wrapped != nil {
		subject = wrapped[1] + wrapped[2]
	}
	if event.Kind != "permission" || !worksubmission.MatchToolApproval([]string{privilegedRule}, subject) {
		return ""
	}
	for _, option := range event.Options {
		if option.Kind == "allow_once" {
			return option.ID
		}
	}
	return ""
}
