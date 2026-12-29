package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestServerLogsRequestsLinesAndFilter(t *testing.T) {
	tests := []struct {
		name     string
		lines    int
		contains string
		query    string
		want     []string
	}{
		{name: "line count only", lines: 50, query: "lines=50", want: []string{"one", "two"}},
		{name: "filter is sent with the count", lines: 5, contains: "409", query: "contains=409&lines=5", want: []string{"one", "two"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var query string
			host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				query = r.URL.Path + "?" + r.URL.RawQuery
				json.NewEncoder(w).Encode(map[string][]string{"lines": tt.want})
			}))
			defer host.Close()
			client, err := New(host.URL, "secret", nil)
			if err != nil {
				t.Fatal(err)
			}
			got, err := client.ServerLogs(context.Background(), tt.lines, tt.contains)
			if err != nil || !reflect.DeepEqual(got, tt.want) || query != "/v1/gateway-logs?"+tt.query {
				t.Errorf("ServerLogs(%d, %q)\n Recv: %#v, %v, %q\n Want %#v, nil, %q", tt.lines, tt.contains, got, err, query, tt.want, "/v1/gateway-logs?"+tt.query)
			}
		})
	}
}
