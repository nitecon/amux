package tools

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestArtifactRenderLiteralDashOptionalFields(t *testing.T) {
	cases := []struct {
		kind, raw string
		want      []string
	}{
		{"get", `{"data":{"artifact":{"artifact_id":"a","subkind":"-","current_version_id":"v"},"current_version":{"artifact_version_id":"v","version_label":"-","body":"-"}}}`, []string{"subkind: -\n", "version_label: -\n", "body:\n    -\n"}},
		{"comments", `{"data":[{"comment_id":"c","child_address":"-","resolution_note":"-","body":"x"}]}`, []string{"child_address: -\n", "resolution_note:\n    -\n"}},
		{"diff", `{"data":{"from_version_id":"-","to_version_id":"v","diff":"text"}}`, []string{"from_version_id: -\n"}},
		{"comments", `{"data":[{"comment_id":"c","body":"one\r\ntwo\r"}]}`, []string{"body:\n    one\n    two\r\n"}},
	}
	for _, tc := range cases {
		out, err := RenderArtifact(tc.kind, "p", "a", json.RawMessage(tc.raw))
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range tc.want {
			if !strings.Contains(out, want) {
				t.Fatalf("%s missing %q: %s", tc.kind, want, out)
			}
		}
	}
}
