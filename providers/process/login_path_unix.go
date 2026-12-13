//go:build !windows

package process

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/rs/zerolog/log"
)

const loginPathMarker = "__AMUX_LOGIN_PATH__"

// UseLoginShellPath puts the user's login-shell PATH in front of the current
// PATH when amux was not started from a terminal. Desktop, launchd and systemd
// launches otherwise get a bare PATH and miss tools such as gh, git, claude
// and codex that the user's shell profile adds.
func UseLoginShellPath(ctx context.Context) {
	if os.Getenv("TERM") != "" {
		return
	}
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/sh"
		if runtime.GOOS == "darwin" {
			shell = "/bin/zsh"
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, shell, "-l", "-c", `printf '`+loginPathMarker+`%s`+loginPathMarker+`' "$PATH"`).Output()
	if err != nil {
		log.Warn().Err(err).Str("shell", shell).Msg("could not read the login shell PATH; keeping the current PATH")
		return
	}
	parts := strings.Split(string(out), loginPathMarker)
	if len(parts) < 3 || parts[1] == "" {
		log.Warn().Str("shell", shell).Msg("login shell printed no PATH; keeping the current PATH")
		return
	}
	path := mergePath(parts[1], os.Getenv("PATH"))
	if err := os.Setenv("PATH", path); err != nil {
		log.Warn().Err(err).Msg("could not apply the login shell PATH")
		return
	}
	log.Debug().Str("shell", shell).Str("path", path).Msg("using login shell PATH")
}

// mergePath returns first followed by the entries of rest it does not already contain.
func mergePath(first, rest string) string {
	seen := map[string]bool{}
	var entries []string
	for _, entry := range filepath.SplitList(first + string(os.PathListSeparator) + rest) {
		if entry == "" || seen[entry] {
			continue
		}
		seen[entry] = true
		entries = append(entries, entry)
	}
	return strings.Join(entries, string(os.PathListSeparator))
}
