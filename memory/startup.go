package memory

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/nitecon/amux/bundledtools"
)

// StartupRecall returns bounded helper recall and whether the directory has a
// usable project name. A missing helper, cancellation, or retrieval failure
// returns empty recall without suppressing otherwise eligible startup guidance.
func StartupRecall(ctx context.Context, directory string) (string, bool) {
	base := filepath.Base(filepath.Clean(directory))
	if base == "." || base == string(filepath.Separator) {
		return "", false
	}
	query := base + " project decisions and conventions"
	path, ok := bundledtools.Path("", os.Getenv("AMUX_BUNDLED_DIR"), "memory")
	if !ok {
		return "", true
	}
	output, err := os.CreateTemp("", "amux-memory-recall-*")
	if err != nil {
		return "", true
	}
	defer func() {
		name := output.Name()
		_ = output.Close()
		_ = os.Remove(name)
	}()

	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, path, "search", "--limit=5", "--", query)
	command.Dir = directory
	command.Env = bundledtools.Environment()
	command.Stdout = output
	command.Stderr = io.Discard
	bundledtools.ConfigureProcess(command)
	if err := command.Run(); err != nil {
		return "", true
	}
	if _, err := output.Seek(0, io.SeekStart); err != nil {
		return "", true
	}
	data, err := io.ReadAll(io.LimitReader(output, 10_000))
	if err != nil {
		return "", true
	}
	text := strings.ToValidUTF8(string(data), "\uFFFD")
	if strings.TrimSpace(text) == "" {
		return "", true
	}
	return text, true
}
