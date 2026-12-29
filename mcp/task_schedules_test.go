package mcp

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	gatewayclient "github.com/nitecon/amux/gateway/client"
)

func TestTaskScheduleToolCallsTheGatewayForEachAction(t *testing.T) {
	tests := []struct {
		name    string
		args    string
		request string
		// body is what the gateway receives, when the case checks it.
		body    string
		wantErr string
	}{
		{name: "add", args: `{"action":"add","name":"hourly","cron":"@hourly","title":"Loop","specification":"Run the loop."}`, request: "POST /v1/projects/demo/schedules"},
		{name: "add for one machine", args: `{"action":"add","name":"hourly","cron":"@hourly","title":"Loop","specification":"Run the loop.","hostname":"alpha"}`, request: "POST /v1/projects/demo/schedules",
			body: `{"name":"hourly","cron":"@hourly","timezone":"UTC","title":"Loop","specification":"Run the loop.","labels":[],"hostname":"alpha"}`},
		{name: "list", args: `{"action":"list"}`, request: "GET /v1/projects/demo/schedules"},
		{name: "update sends only the supplied fields", args: `{"action":"update","name":"hourly","specification":"Run it twice.","hostname":""}`, request: "PATCH /v1/projects/demo/schedules/hourly",
			body: `{"specification":"Run it twice.","hostname":""}`},
		{name: "update every field", args: `{"action":"update","name":"hourly","cron":"@daily","timezone":"America/New_York","title":"Daily","specification":"Other.","labels":["os:linux"],"hostname":"beta"}`, request: "PATCH /v1/projects/demo/schedules/hourly",
			body: `{"cron":"@daily","timezone":"America/New_York","title":"Daily","specification":"Other.","labels":["os:linux"],"hostname":"beta"}`},
		{name: "update without a name", args: `{"action":"update","title":"Daily"}`, wantErr: "name is required"},
		{name: "pause", args: `{"action":"pause","name":"hourly"}`, request: "PATCH /v1/projects/demo/schedules/hourly"},
		{name: "resume", args: `{"action":"resume","name":"hourly"}`, request: "PATCH /v1/projects/demo/schedules/hourly"},
		{name: "remove", args: `{"action":"remove","name":"hourly"}`, request: "DELETE /v1/projects/demo/schedules/hourly"},
		{name: "runs", args: `{"action":"runs","name":"hourly"}`, request: "GET /v1/projects/demo/schedules/hourly/runs"},
		{name: "action that needs a name", args: `{"action":"pause"}`, wantErr: "name is required"},
		{name: "unknown action", args: `{"action":"start","name":"hourly"}`, wantErr: "action must be"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var request, sent string
			host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				request = r.Method + " " + r.URL.Path
				raw, _ := io.ReadAll(r.Body)
				sent = string(raw)
				body := any(map[string]string{"name": "hourly"})
				if r.Method == http.MethodGet {
					body = []any{}
				}
				json.NewEncoder(w).Encode(body)
			}))
			defer host.Close()
			client, err := gatewayclient.New(host.URL, "secret", nil)
			if err != nil {
				t.Fatal(err)
			}
			result := callTaskScheduleTool(context.Background(), client, "demo", json.RawMessage(tt.args))
			text := result.Content[0].Text
			if request != tt.request || result.IsError != (tt.wantErr != "") || !strings.Contains(text, tt.wantErr) {
				t.Errorf("callTaskScheduleTool(%s)\n Recv: %#v, error=%v, %q\n Want %#v, error containing %q", tt.args, request, result.IsError, text, tt.request, tt.wantErr)
			}
			if tt.body != "" && strings.TrimSpace(sent) != tt.body {
				t.Errorf("callTaskScheduleTool(%s) request body\n Recv: %s\n Want %s", tt.args, sent, tt.body)
			}
		})
	}
}
