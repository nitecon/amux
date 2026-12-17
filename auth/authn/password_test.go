package authn

import (
	"strings"
	"testing"
)

const rustArgon2DefaultFixture = "$argon2id$v=19$m=19456,t=2,p=1$MDEyMzQ1Njc4OWFiY2RlZg$69I7qCjDTsQwhQqFvpQJiqEI0lGQvxC84fXE0Ktxca4"

func TestVerifyPasswordAcceptsRustArgon2PHC(t *testing.T) {
	tests := []struct {
		name, password string
		want           bool
	}{
		{name: "correct password", password: "correct horse battery", want: true},
		{name: "incorrect password", password: "incorrect horse battery"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := VerifyPassword(tt.password, rustArgon2DefaultFixture); got != tt.want {
				t.Errorf("VerifyPassword()\n Recv: %#v\n Want: %#v", got, tt.want)
			}
		})
	}
}

func TestHashPasswordUsesRustDefaultsAndUnicodeCharacterPolicy(t *testing.T) {
	tests := []struct {
		name, password string
	}{
		{name: "too short", password: "short"},
		{name: "invalid UTF-8", password: string([]byte{0xff, 'a', 'b', 'c', 'd', 'e', 'f', 'g'})},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := HashPassword(tt.password); err == nil {
				t.Error("HashPassword()\n Recv: nil\n Want: password validation error")
			}
		})
	}
	phc, err := HashPassword("éééééééé")
	if err != nil {
		t.Fatalf("eight Unicode characters rejected: %v", err)
	}
	if !strings.HasPrefix(phc, "$argon2id$v=19$m=19456,t=2,p=1$") {
		t.Fatalf("generated PHC does not use Rust Argon2 defaults: %q", phc)
	}
	if !VerifyPassword("éééééééé", phc) || VerifyPassword("ééééééé", phc) {
		t.Fatal("generated PHC failed password or Unicode character-count checks")
	}
	second, err := HashPassword("éééééééé")
	if err != nil {
		t.Fatal(err)
	}
	if phc == second {
		t.Fatal("password hashes reused the random salt")
	}
}

func TestVerifyPasswordRejectsMalformedAndUnboundedPHC(t *testing.T) {
	tests := []struct {
		name, phc string
	}{
		{name: "malformed", phc: "not-a-phc"},
		{name: "unsupported algorithm", phc: strings.Replace(rustArgon2DefaultFixture, "$argon2id$", "$argon2i$", 1)},
		{name: "unsupported version", phc: strings.Replace(rustArgon2DefaultFixture, "v=19", "v=16", 1)},
		{name: "too much memory", phc: strings.Replace(rustArgon2DefaultFixture, "m=19456", "m=65537", 1)},
		{name: "too many iterations", phc: strings.Replace(rustArgon2DefaultFixture, "t=2", "t=11", 1)},
		{name: "too much parallelism", phc: strings.Replace(rustArgon2DefaultFixture, "p=1", "p=9", 1)},
		{name: "duplicate parameter", phc: strings.Replace(rustArgon2DefaultFixture, "m=19456,", "m=19456,m=19456,", 1)},
		{name: "unknown parameter", phc: strings.Replace(rustArgon2DefaultFixture, "p=1", "p=1,x=2", 1)},
		{name: "invalid salt", phc: strings.Replace(rustArgon2DefaultFixture, "$MDEy", "$a", 1)},
		{name: "oversized PHC", phc: strings.Repeat("x", maxPHCLength+1)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := VerifyPassword("correct horse battery", tt.phc); got {
				t.Errorf("VerifyPassword()\n Recv: %#v\n Want: false", got)
			}
		})
	}
}
