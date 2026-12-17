package hud

import (
	"testing"
	"time"

	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/identity/agent"
)

func TestConversationLabelShowsMachineAgentProviderAndTime(t *testing.T) {
	created := time.Date(2026, 11, 25, 21, 4, 0, 0, time.Local)
	owner := agent.Origin{SessionID: "session-a", Provider: "claude"}
	name := "Registered reviewer"
	host := "Defcon2"
	fleet := "Fleet1"
	tests := []struct {
		name  string
		host  *string
		fleet *string
		want  string
	}{
		{name: "unknown host", want: name + " (Claude) @ Nov 25, 2026 21:04"},
		{name: "owner host", host: &host, want: "Defcon2 - " + name + " (Claude) @ Nov 25, 2026 21:04"},
		{name: "fleet overrides owner host", host: &host, fleet: &fleet, want: "Fleet1 - " + name + " (Claude) @ Nov 25, 2026 21:04"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := storage.Conversation{
				ID: "13599c49-0000", Provider: "claude", Owner: owner, CreatedAt: created.UnixMilli(),
				OwnerHostname: tt.host, FleetHostname: tt.fleet,
				OwnerAttribution: &agent.Attribution{AgentID: "durable-agent", DisplayName: name, Origin: owner},
			}
			if got := conversationLabel(c); got != tt.want {
				t.Errorf("conversationLabel()\n Recv: %#v\n Want: %#v", got, tt.want)
			}
		})
	}
}
