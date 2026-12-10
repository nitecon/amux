package tools

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nitecon/amux/storage"
)

type SessionPeerGateway interface {
	Targets(context.Context, string) ([]storage.RegisteredTarget, error)
}

// SessionPeers lists currently advertised enrolled worker sessions for one project.
func SessionPeers(ctx context.Context, gateway SessionPeerGateway, project string) ([]storage.RegisteredTarget, error) {
	targets, err := gateway.Targets(ctx, project)
	if err != nil {
		return nil, err
	}
	peers := make([]storage.RegisteredTarget, 0, len(targets))
	now := time.Now().UnixMilli()
	for _, target := range targets {
		if target.Agent == nil || target.Agent.Project != project || target.ExpiresAt <= now {
			continue
		}
		peers = append(peers, target)
	}
	return peers, nil
}

func RenderSessionPeers(project string, peers []storage.RegisteredTarget) string {
	var out strings.Builder
	fmt.Fprintf(&out, "Live enrolled sessions for %s:\n", project)
	if len(peers) == 0 {
		out.WriteString("  none\n")
	}
	for _, peer := range peers {
		host := "unknown"
		if peer.Hostname != nil && *peer.Hostname != "" {
			host = *peer.Hostname
		}
		fmt.Fprintf(&out, "  %s  session=%s  machine=%s  host=%s  provider=%s  os=%s\n", peer.Agent.DisplayName, peer.Target.Origin.SessionID, peer.Agent.MachineID, host, peer.Target.Origin.Provider, peer.Target.Origin.OS)
	}
	return out.String()
}
