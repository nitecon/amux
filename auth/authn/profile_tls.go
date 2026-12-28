package authn

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/nitecon/amux/desktop/hidewindow"
)

// ProfileServerTLSNames adds local names to the configured server SANs.
func ProfileServerTLSNames(ctx context.Context, configured []string) []string {
	names := make([]string, 0, len(configured)+4)
	add := func(name string) {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	for _, name := range configured {
		add(name)
	}
	for _, name := range []string{"localhost", "127.0.0.1", "::1"} {
		add(name)
	}

	lookupCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	lookup := exec.CommandContext(lookupCtx, "hostname", "-f")
	hidewindow.Apply(lookup)
	resolved, _ := lookup.Output()
	hostname, _ := os.Hostname()
	for _, candidate := range []string{string(resolved), hostname} {
		name := strings.TrimSuffix(strings.TrimSpace(candidate), ".")
		if ValidateProfileTLSNames([]string{name}) == nil && !strings.Contains(name, "*") {
			add(name)
			break
		}
	}
	return names
}

// ValidateProfileTLSNames validates configured DNS and IP names for profile certificates.
func ValidateProfileTLSNames(names []string) error {
	if len(names) == 0 {
		return fmt.Errorf("profile TLS requires at least one DNS or IP name")
	}
	for _, name := range names {
		if name == "" || strings.TrimSpace(name) != name || strings.ContainsAny(name, "\x00/\\") {
			return fmt.Errorf("invalid profile TLS name")
		}
		if net.ParseIP(name) != nil {
			continue
		}
		candidate := strings.TrimPrefix(name, "*.")
		if candidate == name && strings.Contains(name, "*") {
			return fmt.Errorf("invalid profile TLS name")
		}
		if len(candidate) == 0 || len(candidate) > 253 || !profileDNSNamePattern.MatchString(candidate) {
			return fmt.Errorf("invalid profile TLS name")
		}
		for _, label := range strings.Split(candidate, ".") {
			if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
				return fmt.Errorf("invalid profile TLS name")
			}
		}
	}
	return nil
}

var profileDNSNamePattern = regexp.MustCompile(`^[A-Za-z0-9.-]+$`)
