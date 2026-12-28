package client

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"testing"

	server "github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/identity/agent"
)

func TestMachineSettingsAndReduceTaskAgentLimitAgainstRealServer(t *testing.T) {
	_, hostname := agent.MachineMetadata()
	if hostname == nil {
		t.Skip("this machine has no usable hostname")
	}
	tests := []struct {
		name    string
		saved   []storage.MachineSetting
		running int
		want    []storage.MachineSetting
	}{
		{name: "listed machine is lowered to its running count", saved: []storage.MachineSetting{{Hostname: "other", MaxTaskAgents: 9}, {Hostname: *hostname, MaxTaskAgents: 20}}, running: 4,
			want: []storage.MachineSetting{{Hostname: "other", MaxTaskAgents: 9}, {Hostname: *hostname, MaxTaskAgents: 4}}},
		{name: "running count above the limit changes nothing", saved: []storage.MachineSetting{{Hostname: *hostname, MaxTaskAgents: 3}}, running: 8,
			want: []storage.MachineSetting{{Hostname: *hostname, MaxTaskAgents: 3}}},
		{name: "the limit never drops below one", saved: []storage.MachineSetting{{Hostname: *hostname, MaxTaskAgents: 3}}, running: 0,
			want: []storage.MachineSetting{{Hostname: *hostname, MaxTaskAgents: 1}}},
		{name: "unlisted machine is added with the lower limit", saved: []storage.MachineSetting{}, running: 6,
			want: []storage.MachineSetting{{Hostname: *hostname, MaxTaskAgents: 6}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			store, err := openGatewayClientFixture(ctx, filepath.Join(t.TempDir(), "machines.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			handler, err := server.NewHandler(store, "secret")
			if err != nil {
				t.Fatal(err)
			}
			host := httptest.NewServer(handler)
			defer host.Close()
			client, err := New(host.URL, "secret", nil)
			if err != nil {
				t.Fatal(err)
			}
			saved, err := client.SetMachineSettings(ctx, tt.saved)
			if err != nil || !reflect.DeepEqual(saved, tt.saved) {
				t.Fatalf("SetMachineSettings(%+v)\n Recv: %#v, %v\n Want %#v", tt.saved, saved, err, tt.saved)
			}
			if err := client.ReduceTaskAgentLimit(ctx, tt.running); err != nil {
				t.Fatalf("ReduceTaskAgentLimit(%d)\n Recv: %#v\n Want nil", tt.running, err)
			}
			got, _, err := client.MachineSettings(ctx)
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Errorf("MachineSettings()\n Recv: %#v, %v\n Want %#v", got, err, tt.want)
			}
		})
	}
}
