package worker

import (
	"encoding/json"
	"testing"

	"github.com/nitecon/amux/conversation"
)

func TestPrivilegedOptionApprovesOnlyOneNonInteractiveSudoCommand(t *testing.T) {
	options := []conversation.PermissionOption{{ID: "allow", Kind: "allow_once"}, {ID: "deny", Kind: "reject_once"}}
	option := func(provider string, data any) string {
		raw, _ := json.Marshal(data)
		return privilegedOption(provider, conversation.Event{Kind: "permission", RequestID: "1", Options: options, Data: raw})
	}
	claude := func(command string) any {
		return map[string]any{"tool_name": "Bash", "input": map[string]string{"command": command}}
	}
	codex := func(command string) any { return map[string]any{"kind": "command", "command": command} }
	for command, want := range map[string]string{
		"sudo -n true":                     "allow",
		"sudo -n systemctl restart nginx":  "allow",
		"sudo true":                        "",
		"sudo -n":                          "",
		"sudo -S -n true":                  "",
		"echo sudo -n true":                "",
		"sudo -n true && rm -rf /tmp/x":    "",
		"sudo -n true; id":                 "",
		"sudo -n cat /etc/shadow > /tmp/x": "",
		"sudo -n echo $HOME":               "",
		"git status":                       "",
	} {
		if got := option("claude", claude(command)); got != want {
			t.Errorf("claude %q: option = %q, want %q", command, got, want)
		}
		if got := option("codex", codex(command)); got != want {
			t.Errorf("codex %q: option = %q, want %q", command, got, want)
		}
		if got := option("codex", codex("/bin/bash -lc '"+command+"'")); got != want {
			t.Errorf("codex wrapped %q: option = %q, want %q", command, got, want)
		}
	}
	for name, got := range map[string]string{
		"codex double-quoted wrapper": option("codex", codex(`/usr/bin/zsh -lc "sudo -n sh -c 'id -u'"`)),
		"codex system sh wrapper":     option("codex", codex("/bin/sh -c 'sudo -n true'")),
		"claude Bash tool":            option("claude", claude("sudo -n true")),
		"codex command execution":     option("codex", codex("sudo -n true")),
	} {
		if got != "allow" {
			t.Errorf("%s was not approved", name)
		}
	}
	for name, got := range map[string]string{
		"wrapper in another directory":   option("codex", codex("/tmp/evil/bash -lc 'sudo -n true'")),
		"wrapper resolved through PATH":  option("codex", codex("bash -lc 'sudo -n true'")),
		"wrapper with a second argument": option("codex", codex("/bin/bash -lc 'sudo -n true' 'extra'")),
		"wrapper with joined quoting":    option("codex", codex(`/bin/bash -lc 'sudo -n echo '"'"'x'"'"''`)),
		"non-shell wrapper":              option("codex", codex("ssh -c 'sudo -n true'")),
		"wrapper around a Claude call":   option("claude", claude("/bin/bash -lc 'sudo -n true'")),
		"Codex request of another kind":  option("codex", map[string]any{"kind": "humanCommand", "command": "sudo -n true"}),
		"Codex request without a kind":   option("codex", map[string]any{"command": "sudo -n true"}),
		"Codex-shaped Claude request":    option("claude", codex("sudo -n true")),
		"Claude-shaped Codex request":    option("codex", claude("sudo -n true")),
		"another Claude tool":            option("claude", map[string]any{"tool_name": "mcp__ops__run", "input": map[string]string{"command": "sudo -n true"}}),
		"a tool named like the command":  option("claude", map[string]any{"tool_name": "sudo -n true"}),
		"ACP raw input":                  option("antigravity", map[string]any{"toolCall": map[string]any{"name": "shell", "rawInput": map[string]string{"command": "sudo -n true"}}}),
		"another provider, Claude shape": option("antigravity", claude("sudo -n true")),
		"another provider, Codex shape":  option("antigravity", codex("sudo -n true")),
		"unknown provider":               option("", codex("sudo -n true")),
	} {
		if got != "" {
			t.Errorf("%s was approved with option %q", name, got)
		}
	}
	raw, _ := json.Marshal(codex("sudo -n true"))
	if got := privilegedOption("codex", conversation.Event{Kind: "permission", Options: options[1:], Data: raw}); got != "" {
		t.Fatalf("approved without an allow-once option: %q", got)
	}
	if got := privilegedOption("codex", conversation.Event{Kind: "tool_call", Options: options, Data: raw}); got != "" {
		t.Fatalf("approved an event that is not a permission request: %q", got)
	}
}
