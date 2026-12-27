package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nitecon/amux/providers/process"
	"github.com/nitecon/amux/update"
)

// verifyBundle checks a package against its manifest: every listed file is
// present with the listed hash, and the package holds nothing else. Paths are
// relative to the installation directory, or to Contents in a macOS app.
func verifyBundle(files map[string][]byte, target string, p platform) (update.Build, error) {
	var b update.Build
	manifestPath, executable := update.ManifestName, p.binary()
	if p.os == "darwin" {
		manifestPath, executable = "Resources/"+update.ManifestName, "MacOS/"+p.binary()
	}
	if err := json.Unmarshal(files[manifestPath], &b); err != nil {
		return b, err
	}
	if b.Target != target || b.GoOS != p.os || b.GoArch != p.arch || !tagPattern.MatchString(b.Tag) || b.Version != strings.TrimPrefix(b.Tag, "v") || !revisionPattern.MatchString(b.Revision) {
		return b, fmt.Errorf("invalid bundle metadata")
	}
	listed := map[string]bool{manifestPath: true}
	for _, file := range b.Files {
		data, ok := files[file.Path]
		if !ok || listed[file.Path] {
			return b, fmt.Errorf("manifest file %s is missing or listed twice", file.Path)
		}
		listed[file.Path] = true
		// The macOS app signature covers the executable.
		if p.os == "darwin" && file.Path == executable && file.SHA256 == "" {
			continue
		}
		if digest(data) != file.SHA256 {
			return b, fmt.Errorf("%s failed checksum verification", file.Path)
		}
	}
	if !listed[executable] {
		return b, fmt.Errorf("manifest does not list the executable %s", executable)
	}
	for name := range files {
		if !listed[name] && !(p.os == "darwin" && strings.HasPrefix(name, "_CodeSignature/")) {
			return b, fmt.Errorf("bundle file %s is not in the manifest", name)
		}
	}
	return b, nil
}

func macMemberName(name string) string {
	if !strings.HasPrefix(name, macContents+"/") || path.Clean(name) != name || strings.ContainsAny(name, "\\:") {
		return ""
	}
	return name
}

// bundlePayload names a package's files the way its manifest does.
func bundlePayload(files map[string][]byte, p platform) map[string][]byte {
	if p.os != "darwin" {
		return files
	}
	payload := make(map[string][]byte, len(files))
	for name, content := range files {
		payload[strings.TrimPrefix(name, macContents+"/")] = content
	}
	return payload
}

func smoke(target string, p platform, directory, archivePath, revision, sourceBin string) error {
	if sourceBin == "" {
		previous, err := previousBundle(target, p)
		if err != nil {
			return err
		}
		baselineDir := filepath.Join(directory, "baseline")
		if err := writeFiles(baselineDir, previous); err != nil {
			return err
		}
		if err := smokeExecutables(baselineDir, p, true, ""); err != nil {
			return err
		}
	}
	file, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	data, err := readBounded(file)
	file.Close()
	if err != nil {
		return err
	}
	selector := flatName
	if p.os == "darwin" {
		selector = macMemberName
	}
	files, err := selectArchive(data, p.archiveExtension() == ".zip", selector)
	if err != nil {
		return err
	}
	b, err := verifyBundle(bundlePayload(files, p), target, p)
	if err != nil {
		return err
	}
	if b.Revision != revision {
		return fmt.Errorf("candidate revision does not match %s", revision)
	}
	if sourceBin != "" {
		return smokeUpdate(p, sourceBin, b.Tag, data, files)
	}
	if err = writeFiles(directory, files); err != nil {
		return err
	}
	fmt.Printf("Verified package %s (%s)\n", b.Version, b.Revision)
	return smokeExecutables(directory, p, false, b.Version)
}

func smokeExecutables(dir string, p platform, baseline bool, version string) error {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	if p.os == "darwin" {
		// Older releases used shallow verification. New packages must pass
		// recursive verification before distribution.
		if err := verifyMacSignature(filepath.Join(dir, macApp), !baseline); err != nil {
			return err
		}
		dir = filepath.Join(dir, macExecutables)
	}
	cli := exec.Command(filepath.Join(dir, p.binary()), "--help")
	output, err := cli.CombinedOutput()
	if baseline && err != nil {
		output, err = exec.Command(cli.Path, "server", "run", "--help").CombinedOutput()
	}
	if err != nil || !bytes.Contains(bytes.ToLower(output), []byte("amux")) {
		return fmt.Errorf("CLI smoke failed: %s (%v)", output, err)
	}
	if version != "" {
		want := "amux version " + version
		output, err := exec.Command(cli.Path, "--version").CombinedOutput()
		if err != nil || strings.TrimSpace(string(output)) != want {
			return fmt.Errorf("--version did not match manifest version %s: %q (%v)", version, output, err)
		}
		return smokeNativeMCP(cli.Path)
	}
	return nil
}

func smokeNativeMCP(executable string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	work, err := os.MkdirTemp("", "amux-mcp-smoke-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	const contents = "helper-free MCP checkout"
	if err := os.WriteFile(filepath.Join(work, "README.md"), []byte(contents), 0600); err != nil {
		return err
	}
	command := exec.CommandContext(ctx, executable, "--directory", work)
	command.Env = append(os.Environ(), process.ManagedMCPEnv+"=1", "AMUX_DESKTOP_GUIDANCE=")
	client := sdk.NewClient(&sdk.Implementation{Name: "amux-release-smoke", Version: "1"}, nil)
	session, err := client.Connect(ctx, &sdk.CommandTransport{Command: command}, nil)
	if err != nil {
		return fmt.Errorf("start packaged MCP: %w", err)
	}
	defer session.Close()
	catalog, err := session.ListTools(ctx, nil)
	if err != nil {
		return err
	}
	want := map[string]bool{"code_symbols": true, "memory_search": true}
	for _, tool := range catalog.Tools {
		delete(want, tool.Name)
	}
	if len(want) != 0 {
		return fmt.Errorf("packaged MCP is missing native tools: %v", want)
	}
	result, err := session.CallTool(ctx, &sdk.CallToolParams{
		Name: "code_read", Arguments: map[string]string{"file": "README.md"},
	})
	if err != nil {
		return err
	}
	for _, item := range result.Content {
		if text, ok := item.(*sdk.TextContent); ok && !result.IsError && strings.Contains(text.Text, contents) {
			return nil
		}
	}
	return fmt.Errorf("packaged MCP could not read its checkout: %+v", result)
}

func smokeUpdate(p platform, sourceBin, tag string, archive []byte, expected map[string][]byte) error {
	root, err := os.MkdirTemp("", "amux-upgrade-smoke-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(root)
	installed := filepath.Join(root, "install")
	files := make(map[string][]byte)
	for _, name := range []string{p.binary()} {
		files[name], err = os.ReadFile(filepath.Join(sourceBin, name))
		if err != nil {
			return err
		}
	}
	files["user-file.txt"] = []byte("preserve me")
	// An installation without a manifest predates them; its legacy executables go.
	legacy := "amux-desktop" + p.suffix
	files[legacy] = []byte("legacy")
	if err := writeFiles(installed, files); err != nil {
		return err
	}
	cache, cacheKey := filepath.Join(root, "cache"), "XDG_CACHE_HOME"
	cacheEnv := cache
	switch p.os {
	case "windows":
		cacheKey = "LOCALAPPDATA"
	case "darwin":
		cacheKey = "HOME"
		cache = filepath.Join(cacheEnv, "Library", "Caches")
	}
	stage := filepath.Join(cache, "amux", "updates", tag)
	archiveName := "bundle" + p.archiveExtension()
	metadata, err := json.Marshal(map[string]string{"tag": tag, "digest": digest(archive)})
	if err != nil {
		return err
	}
	if err := writeFiles(stage, map[string][]byte{archiveName: archive, "verified.json": metadata}); err != nil {
		return err
	}
	cli := p.binary()
	helper := filepath.Join(root, "amux-handoff"+p.suffix)
	if err := os.WriteFile(helper, files[cli], 0755); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, helper, "update", "--staged", filepath.Join(stage, archiveName),
		"--executable", filepath.Join(installed, cli), "--parent-pid", "0", "--wait-pids", "[]",
		"--restart-args", `["--help"]`, "--cache-root", cache)
	command.Env = append(os.Environ(), cacheKey+"="+cacheEnv)
	if output, err := command.CombinedOutput(); err != nil {
		return fmt.Errorf("run packaged updater: %w\n%s", err, output)
	}
	report, err := os.ReadFile(filepath.Join(stage, "install.log"))
	if err != nil || strings.TrimSpace(string(report)) != "update completed" {
		return fmt.Errorf("verify update completion: %q (%v)", report, err)
	}
	expected["user-file.txt"] = files["user-file.txt"]
	for name, want := range expected {
		got, err := os.ReadFile(filepath.Join(installed, filepath.FromSlash(name)))
		if err != nil || !bytes.Equal(got, want) {
			return fmt.Errorf("installed %s differs from expected contents (%v)", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(installed, legacy)); p.os != "darwin" && !os.IsNotExist(err) {
		return fmt.Errorf("update left the legacy executable %s installed (%v)", legacy, err)
	}
	fmt.Printf("Verified helper-free update and restart for %s\n", tag)
	return nil
}
