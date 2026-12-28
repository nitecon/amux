package hud

import (
	"slices"
	"testing"

	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/identity/agent"
)

func TestRosterGroupsAgentsByMachineAndFilters(t *testing.T) {
	tab := func(name, provider, host, platform string) conversationAgentTab {
		id := name
		presence := storage.PresenceAgent{Origin: agent.Origin{Provider: provider, OS: platform}, AgentID: &id}
		if host != "" {
			presence.Hostname = &host
		}
		return conversationAgentTab{agent: storage.AgentPresence{PresenceAgent: presence}, name: name, external: true}
	}
	agents := []conversationAgentTab{
		tab("Leo", "antigravity", "build-01", "linux"),
		tab("Priya", "claude", "build-01", "linux"),
		tab("Noor", "claude", "studio", "macos"),
		tab("Sara", "codex", "build-01", "windows"),
		tab("Stray", "codex", "", "windows"),
	}
	tests := []struct {
		name   string
		filter string
		want   []string
	}{
		{name: "no filter lists every machine in order", want: []string{"linux build-01: Leo Priya", "macos studio: Noor", "windows build-01: Sara", "windows unknown machine: Stray"}},
		{name: "machine name keeps all of its agents", filter: "build", want: []string{"linux build-01: Leo Priya", "windows build-01: Sara"}},
		{name: "agent name ignores case and spaces", filter: "  PRI ", want: []string{"linux build-01: Priya"}},
		{name: "provider id", filter: "antigravity", want: []string{"linux build-01: Leo"}},
		{name: "provider label", filter: "agy", want: []string{"linux build-01: Leo"}},
		{name: "provider across machines", filter: "claude", want: []string{"linux build-01: Priya", "macos studio: Noor"}},
		{name: "no match", filter: "nobody", want: []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := []string{}
			for _, machine := range rosterMachines(agents, tt.filter) {
				line := machine.platform + " " + machine.host + ":"
				for _, member := range machine.agents {
					line += " " + member.name
				}
				got = append(got, line)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("rosterMachines(%q)\n Recv: %#v\n Want %#v", tt.filter, got, tt.want)
			}
		})
	}
}
