package worker

import (
	"encoding/json"
	"testing"

	"github.com/nitecon/amux/conversation"
)

func TestPrivilegedOptionApprovesOnlyOneNonInteractiveSudoCommand(t *testing.T) {
	options := []conversation.PermissionOption{{ID: "allow", Kind: "allow_once"}, {ID: "deny", Kind: "reject_once"}}
	for command, want := range map[string]string{
		"sudo -n true":                              "allow",
		"sudo -n systemctl restart nginx":           "allow",
		"/bin/bash -lc 'sudo -n true'":              "allow",
		`/bin/zsh -lc "sudo -n sh -c 'id -u'"`:      "allow",
		"sudo true":                                 "",
		"sudo -n":                                   "",
		"sudo -S -n true":                           "",
		"echo sudo -n true":                         "",
		"sudo -n true && rm -rf /tmp/x":             "",
		"sudo -n true; id":                          "",
		"sudo -n cat /etc/shadow > /tmp/x":          "",
		"sudo -n echo $HOME":                        "",
		"/bin/bash -lc 'sudo -n true | tee /tmp/x'": "",
		"/bin/bash -lc 'sudo -n true' 'extra'":      "",
		`/bin/bash -lc 'sudo -n echo '"'"'x'"'"''`:  "",
		"ssh -c 'sudo -n true'":                     "",
		"git status":                                "",
	} {
		for provider, data := range map[string]any{
			"claude": map[string]any{"tool_name": "Bash", "input": map[string]string{"command": command}},
			"codex":  map[string]any{"command": command},
		} {
			raw, _ := json.Marshal(data)
			event := conversation.Event{Kind: "permission", RequestID: "1", Options: options, Data: raw}
			if got := privilegedOption(event); got != want {
				t.Errorf("%s %q: option = %q, want %q", provider, command, got, want)
			}
		}
	}
	raw, _ := json.Marshal(map[string]string{"command": "sudo -n true"})
	if got := privilegedOption(conversation.Event{Kind: "permission", Options: options[1:], Data: raw}); got != "" {
		t.Fatalf("approved without an allow-once option: %q", got)
	}
}
