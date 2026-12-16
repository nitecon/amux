package social

import (
	"strings"
	"testing"
)

func TestConfigured(t *testing.T) {
	tests := []struct {
		name    string
		adapter string
		guild   string
		token   string
		want    int
		wantErr string
	}{
		{name: "disabled"},
		{name: "discord enabled", adapter: "discord", guild: "100", token: "synthetic-token", want: 1},
		{name: "missing token", adapter: "discord", guild: "100", wantErr: "Discord bot token is required"},
		{name: "invalid guild", adapter: "discord", guild: "invalid", token: "synthetic-token", wantErr: "invalid Discord guild ID"},
		{name: "unknown adapter", adapter: "unknown", wantErr: "unknown social adapter"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			settings := map[string]AdapterConfig{}
			if tt.adapter != "" {
				settings[tt.adapter] = AdapterConfig{Token: tt.token, ServerID: tt.guild}
			}
			got, err := Configured(settings)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("Configured() error\n Recv: %v\n Want: %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || len(got) != tt.want || (tt.want == 1 && got["discord"] == nil) {
				t.Errorf("Configured()\n Recv: %d adapters, %v\n Want: %d adapters and no error", len(got), err, tt.want)
			}
		})
	}
}
