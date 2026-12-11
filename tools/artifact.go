package tools

import (
	"fmt"
	"strings"
)

// ArtifactCommentTarget applies the pinned artifact comment target defaults.
func ArtifactCommentTarget(artifactID, kind, targetID string) (string, string, error) {
	if strings.TrimSpace(artifactID) == "" {
		return "", "", fmt.Errorf("artifact identifier is required")
	}
	if kind == "" {
		kind = "artifact"
	}
	if targetID == "" {
		targetID = artifactID
	}
	if strings.TrimSpace(kind) == "" || strings.TrimSpace(targetID) == "" {
		return "", "", fmt.Errorf("comment target is required")
	}
	return kind, targetID, nil
}
