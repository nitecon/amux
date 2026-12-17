package authz

import (
	"slices"
	"strings"
	"testing"
)

func TestAuthorizeArtifact(t *testing.T) {
	required := []string{"artifacts.read", "artifacts.write"}
	tests := []struct {
		name         string
		access       ArtifactAccess
		wantBoundary string
		wantError    string
	}{
		{name: "trusted gateway", wantBoundary: "trusted-single-tenant"},
		{name: "exact scopes", access: ArtifactAccess{Enforced: true, Project: "demo", ClaimedProject: " demo ", ClaimedScopes: "artifacts.read,\tartifacts.write"}, wantBoundary: "project-scoped"},
		{name: "namespace wildcard", access: ArtifactAccess{Enforced: true, Project: "demo", ClaimedProject: "demo", ClaimedScopes: "artifacts.*"}, wantBoundary: "project-scoped"},
		{name: "global wildcard", access: ArtifactAccess{Enforced: true, Project: "demo", ClaimedProject: "demo", ClaimedScopes: "*"}, wantBoundary: "project-scoped"},
		{name: "missing scope", access: ArtifactAccess{Enforced: true, Project: "demo", ClaimedProject: "demo", ClaimedScopes: "artifacts.read"}, wantError: "missing scopes artifacts.write"},
		{name: "mismatched project", access: ArtifactAccess{Enforced: true, Project: "demo", ClaimedProject: "other", ClaimedScopes: "*"}, wantError: "missing or mismatched x-agent-project"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := AuthorizeArtifact(tt.access, required...)
			if tt.wantError != "" {
				if err == nil || !strings.HasSuffix(err.Error(), tt.wantError) || got.Boundary != "" || len(got.RequiredScopes) != 0 {
					t.Errorf("AuthorizeArtifact(%+v)\n Recv: %+v, %v\n Want: empty decision and error ending in %q", tt.access, got, err, tt.wantError)
				}
				return
			}
			if err != nil || got.Boundary != tt.wantBoundary || !slices.Equal(got.RequiredScopes, required) {
				t.Errorf("AuthorizeArtifact(%+v)\n Recv: %+v, %v\n Want: boundary %q, scopes %v", tt.access, got, err, tt.wantBoundary, required)
			}
		})
	}
}
