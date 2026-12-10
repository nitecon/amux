package tools

import "testing"

func TestArtifactCommentTargetDefaults(t *testing.T) {
	for _, tc := range []struct {
		id, kind, target, wantKind, wantTarget string
		bad                                    bool
	}{
		{"artifact-rust", "", "", "artifact", "artifact-rust", false},
		{"artifact-rust", "artifact_version", "version-rust", "artifact_version", "version-rust", false},
		{"artifact-rust", "artifact_version", "", "artifact_version", "artifact-rust", false},
		{" ", "", "", "", "", true},
	} {
		kind, target, err := ArtifactCommentTarget(tc.id, tc.kind, tc.target)
		if (err != nil) != tc.bad || (!tc.bad && (kind != tc.wantKind || target != tc.wantTarget)) {
			t.Fatalf("target(%q,%q,%q)=%q,%q,%v", tc.id, tc.kind, tc.target, kind, target, err)
		}
	}
}
