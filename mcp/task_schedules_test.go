package mcp

import (
	"context"
	"encoding/json"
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
		wantErr string
	}{
		{name: "add", args: `{"action":"add","name":"hourly","cron":"@hourly","title":"Loop","specification":"Run the loop."}`, request: "POST /v1/projects/demo/schedules"},
		{name: "list", args: `{"action":"list"}`, request: "GET /v1/projects/demo/schedules"},
		{name: "pause", args: `{"action":"pause","name":"hourly"}`, request: "PATCH /v1/projects/demo/schedules/hourly"},
		{name: "resume", args: `{"action":"resume","name":"hourly"}`, request: "PATCH /v1/projects/demo/schedules/hourly"},
		{name: "remove", args: `{"action":"remove","name":"hourly"}`, request: "DELETE /v1/projects/demo/schedules/hourly"},
		{name: "runs", args: `{"action":"runs","name":"hourly"}`, request: "GET /v1/projects/demo/schedules/hourly/runs"},
		{name: "action that needs a name", args: `{"action":"pause"}`, wantErr: "name is required"},
		{name: "unknown action", args: `{"action":"start","name":"hourly"}`, wantErr: "action must be"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var request string
			host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				request = r.Method + " " + r.URL.Path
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
		})
	}
}
