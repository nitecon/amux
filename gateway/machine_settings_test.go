package gateway

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	"github.com/nitecon/amux/storage"
)

func TestMachineSettingsRoutes(t *testing.T) {
	saved := `{"machines":[{"hostname":"alpha","max_task_agents":10},{"hostname":"beta","max_task_agents":20}]}`
	tests := []struct {
		name       string
		method     string
		path       string
		body       string
		bearer     string
		wantStatus int
		// wantList is the saved list after the request.
		wantList []storage.MachineSetting
	}{
		{name: "read requires the bearer", method: http.MethodGet, path: "/v1/machines", wantStatus: http.StatusUnauthorized,
			wantList: []storage.MachineSetting{{Hostname: "alpha", MaxTaskAgents: 10}, {Hostname: "beta", MaxTaskAgents: 20}}},
		{name: "read returns the list", method: http.MethodGet, path: "/v1/machines", bearer: pluginSettingsTestKey, wantStatus: http.StatusOK,
			wantList: []storage.MachineSetting{{Hostname: "alpha", MaxTaskAgents: 10}, {Hostname: "beta", MaxTaskAgents: 20}}},
		{name: "replace reorders the list", method: http.MethodPut, path: "/v1/machines", bearer: pluginSettingsTestKey,
			body:       `{"machines":[{"hostname":"beta","max_task_agents":5},{"hostname":"alpha","max_task_agents":10}]}`,
			wantStatus: http.StatusOK, wantList: []storage.MachineSetting{{Hostname: "beta", MaxTaskAgents: 5}, {Hostname: "alpha", MaxTaskAgents: 10}}},
		{name: "replace rejects duplicates", method: http.MethodPut, path: "/v1/machines", bearer: pluginSettingsTestKey,
			body:       `{"machines":[{"hostname":"beta","max_task_agents":5},{"hostname":"BETA","max_task_agents":10}]}`,
			wantStatus: http.StatusBadRequest, wantList: []storage.MachineSetting{{Hostname: "alpha", MaxTaskAgents: 10}, {Hostname: "beta", MaxTaskAgents: 20}}},
		{name: "replace rejects a limit above one thousand", method: http.MethodPut, path: "/v1/machines", bearer: pluginSettingsTestKey,
			body:       `{"machines":[{"hostname":"beta","max_task_agents":1001}]}`,
			wantStatus: http.StatusBadRequest, wantList: []storage.MachineSetting{{Hostname: "alpha", MaxTaskAgents: 10}, {Hostname: "beta", MaxTaskAgents: 20}}},
		{name: "replace requires a list", method: http.MethodPut, path: "/v1/machines", bearer: pluginSettingsTestKey, body: `{}`,
			wantStatus: http.StatusBadRequest, wantList: []storage.MachineSetting{{Hostname: "alpha", MaxTaskAgents: 10}, {Hostname: "beta", MaxTaskAgents: 20}}},
		{name: "machine lowers its limit", method: http.MethodPut, path: "/v1/machines/Alpha/task-agent-limit", bearer: pluginSettingsTestKey,
			body: `{"max_task_agents":3}`, wantStatus: http.StatusOK,
			wantList: []storage.MachineSetting{{Hostname: "alpha", MaxTaskAgents: 3}, {Hostname: "beta", MaxTaskAgents: 20}}},
		{name: "a limit is never raised", method: http.MethodPut, path: "/v1/machines/alpha/task-agent-limit", bearer: pluginSettingsTestKey,
			body: `{"max_task_agents":40}`, wantStatus: http.StatusOK,
			wantList: []storage.MachineSetting{{Hostname: "alpha", MaxTaskAgents: 10}, {Hostname: "beta", MaxTaskAgents: 20}}},
		{name: "lowering requires a number", method: http.MethodPut, path: "/v1/machines/alpha/task-agent-limit", bearer: pluginSettingsTestKey,
			body: `{}`, wantStatus: http.StatusBadRequest,
			wantList: []storage.MachineSetting{{Hostname: "alpha", MaxTaskAgents: 10}, {Hostname: "beta", MaxTaskAgents: 20}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store, handler := pluginSettingsFixture(t)
			if response := pluginSettingsRequest(handler, http.MethodPut, "/v1/machines", saved, pluginSettingsTestKey); response.Code != http.StatusOK {
				t.Fatalf("save fixture list: status=%d body=%s", response.Code, response.Body.String())
			}
			response := pluginSettingsRequest(handler, tt.method, tt.path, tt.body, tt.bearer)
			if response.Code != tt.wantStatus {
				t.Errorf("%s %s status\n Recv: %#v %s\n Want %#v", tt.method, tt.path, response.Code, response.Body.String(), tt.wantStatus)
			}
			if tt.method == http.MethodGet && tt.wantStatus == http.StatusOK {
				var listed machineSettingsWire
				if err := json.Unmarshal(response.Body.Bytes(), &listed); err != nil || !reflect.DeepEqual(listed.Machines, tt.wantList) {
					t.Errorf("GET /v1/machines\n Recv: %#v, %v\n Want %#v", listed.Machines, err, tt.wantList)
				}
			}
			got, err := store.MachineSettings(t.Context())
			if err != nil || !reflect.DeepEqual(got, tt.wantList) {
				t.Errorf("saved machine list\n Recv: %#v, %v\n Want %#v", got, err, tt.wantList)
			}
		})
	}
}
