package config

import (
	"strings"
	"testing"
)

func TestServerAutoUpdateDefaultsOffAndRequiresABoolean(t *testing.T) {
	for document, want := range map[string]bool{
		"database: a.db\n":                     false,
		"database: a.db\nauto-update: false\n": false,
		"database: a.db\nauto-update: true\n":  true,
	} {
		settings, err := DecodeServer(strings.NewReader(document))
		if err != nil || settings.AutoUpdate != want {
			t.Fatalf("%q: auto update = %t, err = %v", document, settings.AutoUpdate, err)
		}
	}
	if _, err := DecodeServer(strings.NewReader("database: a.db\nauto-update: sometimes\n")); err == nil {
		t.Fatal("accepted a non-boolean auto-update setting")
	}
	// Optional booleans keep working beside the plain one.
	settings, err := DecodeServer(strings.NewReader("database: a.db\nartifact-auth-enforced: true\n"))
	if err != nil || settings.ArtifactAuthEnforced == nil || !*settings.ArtifactAuthEnforced {
		t.Fatalf("artifact-auth-enforced = %v, err = %v", settings.ArtifactAuthEnforced, err)
	}
}
