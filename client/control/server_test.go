package control

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
)

func TestCheckoutChangeValidation(t *testing.T) {
	dir := "/tmp/projects"
	on, off := true, false
	tests := []struct {
		name    string
		change  CheckoutChange
		wantErr bool
	}{
		{name: "projects directory change", change: CheckoutChange{ProjectsDirectory: &dir}},
		{name: "project checkout binding", change: CheckoutChange{Project: "amux", Checkout: "/tmp/amux"}},
		{name: "project exclusion", change: CheckoutChange{Project: "amux", ExcludeExecution: &on}},
		{name: "auto pull disabled", change: CheckoutChange{AutoPull: &off}},
		{name: "auto pull enabled", change: CheckoutChange{AutoPull: &on}},
		{name: "empty change rejected", change: CheckoutChange{}, wantErr: true},
		{name: "auto pull combined with projects directory rejected", change: CheckoutChange{ProjectsDirectory: &dir, AutoPull: &off}, wantErr: true},
		{name: "auto pull combined with project rejected", change: CheckoutChange{Project: "amux", AutoPull: &off}, wantErr: true},
		{name: "auto pull combined with exclude execution rejected", change: CheckoutChange{AutoPull: &off, ExcludeExecution: &on}, wantErr: true},
		{name: "recreate without checkout rejected", change: CheckoutChange{Project: "amux", Recreate: true}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := filepath.Join(t.TempDir(), "config.yaml")
			var received *CheckoutChange
			stop, err := Serve(cfg, "https://gateway.test", "build", false, func(_ context.Context, change *CheckoutChange) (string, error) {
				received = change
				return "ok", nil
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer stop()
			payload, err := json.Marshal(tt.change)
			if err != nil {
				t.Fatal(err)
			}
			_, err = Request(t.Context(), cfg, http.MethodPatch, "/checkout", payload)
			if (err != nil) != tt.wantErr {
				t.Errorf("PATCH /checkout error\n Recv: %v\n Want err: %v", err, tt.wantErr)
			}
			if !tt.wantErr && received == nil {
				t.Errorf("PATCH /checkout did not deliver change to reload handler")
			}
		})
	}
}

func TestWorkspaceAutoPullEnabled(t *testing.T) {
	on, off := true, false
	tests := []struct {
		name string
		val  *bool
		want bool
	}{
		{name: "default on when unset", want: true},
		{name: "on when true", val: &on, want: true},
		{name: "off when false", val: &off, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := (Workspace{AutoPull: tt.val}).AutoPullEnabled(); got != tt.want {
				t.Errorf("Workspace.AutoPullEnabled()\n Recv: %#v\n Want %#v", got, tt.want)
			}
		})
	}
}
