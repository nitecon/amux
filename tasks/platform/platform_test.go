package platform

import (
	"reflect"
	"testing"
)

// Ported from src/task_platform.rs::explicit_requirements_fail_closed_and_retagging_preserves_other_labels
// and task_store_client_assignment_and_notifier_agree_on_platform_eligibility.
func TestRequiredOS(t *testing.T) {
	tests := []struct {
		name    string
		labels  []string
		want    string
		invalid bool
	}{
		{name: "missing labels"},
		{name: "ordinary Unicode labels", labels: []string{"ordinary", "é", "🚀"}},
		{name: "linux", labels: []string{"os:linux"}, want: "linux"},
		{name: "windows", labels: []string{"os:windows"}, want: "windows"},
		{name: "macos", labels: []string{"os:macos"}, want: "macos"},
		{name: "unknown", labels: []string{"os:plan9"}, invalid: true},
		{name: "value case", labels: []string{"os:Linux"}, invalid: true},
		{name: "prefix case", labels: []string{"OS:linux"}, invalid: true},
		{name: "conflicting", labels: []string{"os:linux", "os:windows"}, invalid: true},
		{name: "duplicate", labels: []string{"os:linux", "os:linux"}, invalid: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := RequiredOS(tt.labels)
			if (err != nil) != tt.invalid || got != tt.want {
				t.Fatalf("RequiredOS(%q) = %q, %v; want %q, invalid=%v", tt.labels, got, err, tt.want, tt.invalid)
			}
			for _, host := range []string{"", "linux", "windows", "macos"} {
				want := !tt.invalid && (tt.want == "" || tt.want == host)
				if Matches(tt.labels, host) != want {
					t.Fatalf("Matches(%q,%q) != %v", tt.labels, host, want)
				}
			}
		})
	}
}

func TestLabelsWithOS(t *testing.T) {
	original := []string{"autoreview-finding", "os:windows", "project"}
	tests := []struct {
		name    string
		input   []string
		os      string
		want    []string
		wantErr bool
	}{
		{name: "replace", input: original, os: "linux", want: []string{"autoreview-finding", "project", "os:linux"}},
		{name: "clear", input: original, want: []string{"autoreview-finding", "project"}},
		{name: "unsupported", input: original, os: "plan9", wantErr: true},
		{name: "repair invalid tags", input: []string{"OS:Windows", "os:plan9", "keep"}, os: "macos", want: []string{"keep", "os:macos"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input := append([]string(nil), tt.input...)
			got, err := LabelsWithOS(input, tt.os)
			if (err != nil) != tt.wantErr || !tt.wantErr && !reflect.DeepEqual(got, tt.want) {
				t.Errorf("LabelsWithOS(%q, %q)\n Recv: %#v, %v\n Want: %#v, error=%v", tt.input, tt.os, got, err, tt.want, tt.wantErr)
			}
			if !reflect.DeepEqual(input, tt.input) {
				t.Errorf("input labels\n Recv: %#v\n Want: %#v", input, tt.input)
			}
		})
	}
}

// Ported from the malformed JSON label cases in src/task_platform.rs.
func TestJSONLabelsFailClosed(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		wantOS  string
		wantErr bool
	}{
		{name: "omitted labels", input: `{"title":"WINDOWS ONLY"}`},
		{name: "null labels", input: `{"labels":null}`},
		{name: "empty labels", input: `{"labels":[]}`},
		{name: "numeric label", input: `{"labels":[12]}`, wantErr: true},
		{name: "mixed labels", input: `{"labels":["os:linux",12]}`, wantErr: true},
		{name: "scalar label", input: `{"labels":"os:linux"}`, wantErr: true},
		{name: "null label", input: `{"labels":[null]}`, wantErr: true},
		{name: "duplicate OS", input: `{"labels":["os:linux","os:linux"]}`, wantErr: true},
		{name: "uppercase prefix", input: `{"labels":["OS:linux"]}`, wantErr: true},
		{name: "object labels", input: `{"labels":{}}`, wantErr: true},
		{name: "unsupported OS", input: `{"labels":["os:plan9"]}`, wantErr: true},
		{name: "boolean labels", input: `{"labels":true}`, wantErr: true},
		{name: "array task", input: `[]`, wantErr: true},
		{name: "null task", input: `null`, wantErr: true},
		{name: "truncated task", input: `{`, wantErr: true},
		{name: "linux task", input: `{"labels":["ordinary","os:linux"]}`, wantOS: "linux"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			labels, err := ParseLabels([]byte(tt.input))
			if (err != nil) != tt.wantErr {
				t.Errorf("ParseLabels(%q)\n Recv: %#v, %v\n Want error: %v", tt.input, labels, err, tt.wantErr)
			}
			if !tt.wantErr && (!Matches(labels, tt.wantOS) || tt.wantOS != "" && Matches(labels, "windows")) {
				t.Errorf("OS matching for %q\n Recv: %#v\n Want: %q", tt.input, labels, tt.wantOS)
			}
		})
	}
}
