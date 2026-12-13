package amuxruntime

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/clientcontrol"
	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/conversation"
	server "github.com/nitecon/amux/gateway"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/update"
)

const (
	autoUpdateOld = "v9.0.0"
	autoUpdateNew = "v9.0.1"
)

// autoUpdateRelease is two really built amux versions and a local release
// origin that publishes the newer one. Both binaries are linked against that
// origin and check for updates every two seconds.
type autoUpdateRelease struct {
	oldCLI, newCLI string
	cliName        string
	triple         string
}

func buildAutoUpdateRelease(t *testing.T) *autoUpdateRelease {
	t.Helper()
	release := &autoUpdateRelease{cliName: "amux"}
	prefix, extension := "", ""
	switch runtime.GOOS + "/" + runtime.GOARCH {
	case "linux/amd64":
		release.triple, prefix, extension = "x86_64-unknown-linux-gnu", "amux-linux-x86_64", ".tar.gz"
	case "windows/amd64":
		release.triple, prefix, extension = "x86_64-pc-windows-msvc", "amux-windows-x86_64", ".zip"
		release.cliName = "amux.exe"
	default:
		t.Skip("the fixture publishes a flat Linux or Windows release")
	}
	assets := map[string][]byte{}
	var published sync.RWMutex
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		published.RLock()
		defer published.RUnlock()
		if body, ok := assets[r.URL.Path]; ok {
			w.Header().Set("Content-Length", fmt.Sprint(len(body)))
			_, _ = w.Write(body)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(origin.Close)

	_, source, _, _ := runtime.Caller(0)
	directory := t.TempDir()
	build := func(version string) string {
		output := filepath.Join(directory, version, release.cliName)
		const pkg = "github.com/nitecon/amux/update"
		flags := fmt.Sprintf("-X main.version=%s -X %s.releaseAPI=%s/latest -X %s.releaseDownload=%s/download/ -X %s.checkInterval=2s -X %s.firstCheck=1s",
			strings.TrimPrefix(version, "v"), pkg, origin.URL, pkg, origin.URL, pkg, pkg)
		command := exec.Command("go", "build", "-trimpath", "-ldflags", flags, "-o", output, "./cmd")
		command.Dir = filepath.Dir(filepath.Dir(source))
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("build amux %s: %v\n%s", version, err, output)
		}
		return output
	}
	release.oldCLI, release.newCLI = build(autoUpdateOld), build(autoUpdateNew)

	files := release.bundle(t, release.newCLI, autoUpdateNew)
	var archive bytes.Buffer
	if extension == ".zip" {
		writer := zip.NewWriter(&archive)
		for name, content := range files {
			header := &zip.FileHeader{Name: name, Method: zip.Deflate}
			header.SetMode(0o755)
			member, err := writer.CreateHeader(header)
			if err == nil {
				_, err = member.Write(content)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
	} else {
		compressor := gzip.NewWriter(&archive)
		writer := tar.NewWriter(compressor)
		for name, content := range files {
			if err := writer.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
				t.Fatal(err)
			}
			if _, err := writer.Write(content); err != nil {
				t.Fatal(err)
			}
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		if err := compressor.Close(); err != nil {
			t.Fatal(err)
		}
	}
	archiveName := prefix + "-" + autoUpdateNew + extension
	sums := []byte(digestOf(archive.Bytes()) + "  " + archiveName + "\n")
	asset := func(name string, body []byte) map[string]any {
		return map[string]any{"name": name, "size": len(body), "digest": "sha256:" + digestOf(body),
			"browser_download_url": origin.URL + "/download/" + autoUpdateNew + "/" + name}
	}
	latest, err := json.Marshal(map[string]any{"tag_name": autoUpdateNew, "target_commitish": "main", "draft": false, "prerelease": false,
		"assets": []any{asset(archiveName, archive.Bytes()), asset("SHA256SUMS", sums)}})
	if err != nil {
		t.Fatal(err)
	}
	published.Lock()
	assets["/latest"] = latest
	assets["/download/"+autoUpdateNew+"/"+archiveName] = archive.Bytes()
	assets["/download/"+autoUpdateNew+"/SHA256SUMS"] = sums
	published.Unlock()
	return release
}

func digestOf(content []byte) string {
	digest := sha256.Sum256(content)
	return hex.EncodeToString(digest[:])
}

// bundle returns the files of a portable release built around cli.
func (r *autoUpdateRelease) bundle(t *testing.T, cli, version string) map[string][]byte {
	t.Helper()
	binary, err := os.ReadFile(cli)
	if err != nil {
		t.Fatal(err)
	}
	suffix := strings.TrimPrefix(r.cliName, "amux")
	gui, tools, memory := "amux-desktop"+suffix, "agent-tools"+suffix, "memory"+suffix
	files := map[string][]byte{
		r.cliName: binary, gui: []byte("desktop " + version), tools: []byte("tools " + version), memory: []byte("memory " + version),
		"models.json": []byte("{\"version\":1,\"models\":[]}\n"), "LICENSE": []byte("license\n"),
	}
	revision := strings.Repeat("a", 40)
	if version == autoUpdateNew {
		revision = strings.Repeat("b", 40)
	}
	build, err := json.Marshal(update.Build{Revision: revision, Version: strings.TrimPrefix(version, "v"), Tag: version, Target: r.triple,
		GoOS: runtime.GOOS, GoArch: runtime.GOARCH, GUIBinary: gui, BinarySHA256: digestOf(binary), GUIBinarySHA256: digestOf(files[gui]),
		BundledSHA256:      map[string]string{tools: digestOf(files[tools]), memory: digestOf(files[memory])},
		ModelCatalogSHA256: digestOf(files["models.json"])})
	if err != nil {
		t.Fatal(err)
	}
	files["BUILD.json"] = append(build, '\n')
	var sums strings.Builder
	for _, name := range []string{r.cliName, gui, tools, memory} {
		sums.WriteString(digestOf(files[name]) + "  " + name + "\n")
	}
	files["SHA256SUMS"] = []byte(sums.String())
	return files
}

// install writes the older release as a portable installation and returns its CLI.
func (r *autoUpdateRelease) install(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	directory := filepath.Join(root, "opt", "amux")
	if err := os.MkdirAll(directory, 0755); err != nil {
		t.Fatal(err)
	}
	for name, content := range r.bundle(t, r.oldCLI, autoUpdateOld) {
		if err := os.WriteFile(filepath.Join(directory, name), content, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cli := filepath.Join(directory, r.cliName)
	if runtime.GOOS == "windows" {
		return cli
	}
	bin := filepath.Join(root, "usr", "local", "bin")
	if err := os.MkdirAll(bin, 0755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(bin, r.cliName)
	if err := os.Symlink(cli, link); err != nil {
		t.Fatal(err)
	}
	return link
}

// installedTag reads the installed release tag; it is empty while the installation cannot be read.
func installedTag(cli string) string {
	cli, err := filepath.EvalSymlinks(cli)
	if err != nil {
		return ""
	}
	var build update.Build
	if data, err := os.ReadFile(filepath.Join(filepath.Dir(cli), "BUILD.json")); err == nil {
		_ = json.Unmarshal(data, &build)
	}
	return build.Tag
}

// isolatedEnvironment keeps a real amux process inside the test's directories.
func isolatedEnvironment(home, cache string, extra ...string) []string {
	return append(append(os.Environ(), "HOME="+home, "USERPROFILE="+home, "XDG_CACHE_HOME="+cache, "LOCALAPPDATA="+cache), extra...)
}

func updatePhases(overview *update.Overview, role string) string {
	// Reports arrive newest first.
	var phases []string
	for i := len(overview.Events) - 1; i >= 0; i-- {
		if event := overview.Events[i]; event.Role == role {
			phases = append(phases, event.Phase)
		}
	}
	return strings.Join(phases, " ")
}

func TestAutoUpdateWithRealBinaries(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs two amux versions")
	}
	release := buildAutoUpdateRelease(t)
	t.Run("server stays on its version while the setting is off", func(t *testing.T) { serverAutoUpdate(t, release, false) })
	t.Run("server installs the release, exits 0 once and returns current", func(t *testing.T) { serverAutoUpdate(t, release, true) })
	t.Run("headless client updates between turns and resumes its task", func(t *testing.T) { clientAutoUpdate(t, release) })
}

func serverAutoUpdate(t *testing.T, release *autoUpdateRelease, enabled bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cli := release.install(t)
	state := t.TempDir()
	settings := filepath.Join(state, "server.yaml")
	document := fmt.Sprintf("database: %q\nlisten: 127.0.0.1:0\nauto-update: %t\n", filepath.Join(state, "gateway.db"), enabled)
	if err := os.WriteFile(settings, []byte(document), 0o600); err != nil {
		t.Fatal(err)
	}

	// The supervisor restarts the server after a clean exit, as systemd does with Restart=always.
	type start struct{ address, version string }
	starts, exits := make(chan start, 8), make(chan error, 8)
	var running *exec.Cmd
	var lock sync.Mutex
	stopped := false
	supervised := make(chan struct{})
	go func() {
		defer close(supervised)
		for {
			command := exec.Command(cli, "server", "--config", settings)
			command.Env = isolatedEnvironment(state, filepath.Join(state, "cache"), "GATEWAY_API_KEY=update-secret")
			output, err := command.StdoutPipe()
			if err == nil {
				lock.Lock()
				if stopped {
					lock.Unlock()
					return
				}
				// Read the version before the process can replace it.
				version := installedTag(cli)
				err = command.Start()
				running = command
				lock.Unlock()
				if err == nil {
					line, _ := bufio.NewReader(output).ReadString('\n')
					starts <- start{strings.TrimSpace(strings.TrimPrefix(line, "listening ")), version}
					_, _ = io.Copy(io.Discard, output)
					err = command.Wait()
				}
			}
			lock.Lock()
			done := stopped
			lock.Unlock()
			if done {
				return
			}
			exits <- err
			if err != nil {
				return
			}
		}
	}()
	defer func() {
		lock.Lock()
		stopped = true
		if running != nil && running.Process != nil {
			_ = running.Process.Kill()
		}
		lock.Unlock()
		<-supervised
	}()
	next := func() start {
		select {
		case started := <-starts:
			return started
		case <-ctx.Done():
			t.Fatal("server did not start")
			return start{}
		}
	}
	overview := func(address string) *update.Overview {
		client, err := gatewayclient.New("http://"+address, "update-secret", nil)
		if err != nil {
			t.Fatal(err)
		}
		for {
			if overview, err := client.Updates(ctx); err == nil {
				return overview
			}
			select {
			case <-ctx.Done():
				t.Fatal("gateway did not answer")
			case <-time.After(50 * time.Millisecond):
			}
		}
	}

	first := next()
	if first.version != autoUpdateOld {
		t.Fatalf("first start ran %s", first.version)
	}
	if !enabled {
		// Several check intervals pass without any update activity.
		select {
		case err := <-exits:
			t.Fatalf("server stopped although auto update is off: %v", err)
		case <-time.After(7 * time.Second):
		}
		status := overview(first.address)
		if status.AutoUpdate || len(status.Events) != 0 || len(status.Installations) != 0 || installedTag(cli) != autoUpdateOld {
			t.Fatalf("auto update acted while off: %+v, installed %s", status, installedTag(cli))
		}
		if _, err := os.Stat(filepath.Join(state, "cache", "amux", "updates")); !os.IsNotExist(err) {
			t.Fatalf("a release was downloaded while auto update is off: %v", err)
		}
		return
	}
	select {
	case err := <-exits:
		if err != nil {
			t.Fatalf("out-of-date server did not exit with status 0: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("out-of-date server did not stop")
	}
	second := next()
	if second.version != autoUpdateNew {
		t.Fatalf("supervisor restarted %s", second.version)
	}
	var status *update.Overview
	for {
		status = overview(second.address)
		if len(status.Installations) == 1 && status.Installations[0].Phase == update.PhaseRestarted {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("restart was not reported: %+v", status)
		case <-time.After(50 * time.Millisecond):
		}
	}
	if installation := status.Installations[0]; installation.Role != "server" || installation.From != autoUpdateOld || installation.To != autoUpdateNew {
		t.Fatalf("installation = %+v", installation)
	}
	if got, want := updatePhases(status, "server"), "running attempt installed restarting restarted"; got != want {
		t.Fatalf("server reports = %q, want %q", got, want)
	}
	// The current server keeps checking and never stops again.
	select {
	case err := <-exits:
		t.Fatalf("current server stopped again: %v", err)
	case <-time.After(7 * time.Second):
	}
	if got := updatePhases(overview(second.address), "server"); got != "running attempt installed restarting restarted" {
		t.Fatalf("current server reported more update activity: %q", got)
	}
}

func clientAutoUpdate(t *testing.T, release *autoUpdateRelease) {
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
	defer cancel()
	home, cache, markers := t.TempDir(), t.TempDir(), t.TempDir()
	const project = "auto-update"
	remote := "https://github.com/nitecon/auto-update"
	canonical, err := projectid.CanonicalRemote(remote)
	if err != nil {
		t.Fatal(err)
	}
	profile := t.TempDir()
	db, err := storage.Open(ctx, filepath.Join(profile, "application.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.InsertProject(ctx, storage.Project{Ident: project, ChannelName: project, Kind: "repo", CanonicalRemote: &canonical}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	// The gateway keeps its address across the restart that turns auto update on.
	ports := make([]string, 2)
	for i := range ports {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		ports[i] = listener.Addr().String()
		listener.Close()
	}
	serverSettings := filepath.Join(t.TempDir(), "server.yaml")
	instance := uuid.NewString()
	startGateway := func(autoUpdate bool) func() {
		gatewaySettings := config.DefaultServer()
		gatewaySettings.Profile, gatewaySettings.ProfileTLSNames, gatewaySettings.SecureInstance = profile, []string{"127.0.0.1"}, instance
		gatewaySettings.Listen, gatewaySettings.DiscoveryBind, gatewaySettings.AutoUpdate = ports[0], ports[1], autoUpdate
		if err := config.SaveServer(serverSettings, gatewaySettings); err != nil {
			t.Fatal(err)
		}
		_, stop := startServerCommand(t, "--config", serverSettings)
		return stop
	}
	stopGateway := startGateway(false)
	defer func() { stopGateway() }()
	var invitation bytes.Buffer
	if err := run(ctx, []string{"server", "peering-key", "--profile", profile}, &invitation, io.Discard, os.Getenv); err != nil {
		t.Fatal(err)
	}
	enroll := func() string {
		t.Helper()
		peer, err := storage.PairRemote(ctx, t.TempDir(), "https://"+ports[0], strings.TrimSpace(invitation.String()))
		if err != nil {
			t.Fatal(err)
		}
		return peer.ProfilePath
	}
	workerProfile, operatorProfile := enroll(), enroll()
	operator, err := gatewayclient.NewEnrolledFromManifest("https://"+ports[0], operatorProfile)
	if err != nil {
		t.Fatal(err)
	}

	checkout := makeConfiguredCheckout(t, t.TempDir(), "checkout", remote)
	origin := t.TempDir()
	for _, args := range [][]string{
		{"-C", origin, "init", "--bare", "--initial-branch=main"},
		{"-C", checkout, "config", "url." + filepath.ToSlash(origin) + ".insteadOf", remote},
		{"-C", checkout, "symbolic-ref", "HEAD", "refs/heads/main"},
		{"-C", checkout, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "Initial project"},
		{"-C", checkout, "push", "origin", "main"},
	} {
		if output, err := exec.CommandContext(ctx, "git", args...).CombinedOutput(); err != nil {
			t.Fatalf("prepare checkout fixture: %v: %s", err, output)
		}
	}
	journal := filepath.Join(t.TempDir(), "workers.db")
	provider, err := json.Marshal([]string{os.Args[0], "-test.run=^TestNativeACPHelper$"})
	if err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, []string{"-add-project", checkout, "--state", journal, "--enrolled-profile", workerProfile, "--project", project, "--agent-command", string(provider)}, io.Discard, io.Discard, os.Getenv); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(home, ".amux", "config.yaml")
	if err := config.SaveClient(configPath, config.Client{EnrolledProfile: workerProfile, WorkerJournal: journal,
		Providers: []string{"antigravity"}, Projects: map[string]string{project: checkout}}); err != nil {
		t.Fatal(err)
	}

	cli := release.install(t)
	logPath := filepath.Join(t.TempDir(), "client.log")
	log, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	client := exec.Command(cli, "headless")
	client.Env = isolatedEnvironment(home, cache, "AMUX_GO_ACP_TEST=1", "AMUX_GO_ACP_MARKER_ROOT="+markers)
	client.Stdout, client.Stderr = log, log
	if err := client.Start(); err != nil {
		t.Fatal(err)
	}
	firstExit := make(chan error, 1)
	go func() { firstExit <- client.Wait() }()
	defer func() {
		// The updated client may be a new process, so stop whichever one holds the profile.
		stopCtx, stop := context.WithTimeout(context.Background(), 20*time.Second)
		defer stop()
		_, _ = clientcontrol.Request(stopCtx, configPath, http.MethodPost, "/shutdown", nil)
		for stopCtx.Err() == nil {
			if lock, err := server.LockProfile(configPath); err == nil {
				lock.Close()
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		_ = client.Process.Kill()
		if t.Failed() {
			output, _ := os.ReadFile(logPath)
			entries, _ := os.ReadDir(markers)
			for _, entry := range entries {
				files, _ := os.ReadDir(filepath.Join(markers, entry.Name()))
				for _, file := range files {
					content, _ := os.ReadFile(filepath.Join(markers, entry.Name(), file.Name()))
					t.Logf("provider marker %s/%s: %q", entry.Name(), file.Name(), content)
				}
			}
			t.Logf("client log:\n%s", output)
		}
	}()
	waitFor := func(message string, ready func() bool) {
		t.Helper()
		for !ready() {
			select {
			case <-ctx.Done():
				t.Fatal(message)
			case <-time.After(50 * time.Millisecond):
			}
		}
	}
	runningBuild := func() string {
		probe, stop := context.WithTimeout(ctx, time.Second)
		defer stop()
		response, err := clientcontrol.Open(probe, configPath, http.MethodGet, "/status", nil)
		if err != nil {
			return ""
		}
		defer response.Body.Close()
		return response.Header.Get(clientcontrol.BuildHeader)
	}
	phases := func() string {
		overview, err := operator.Updates(ctx)
		if err != nil {
			return "unavailable"
		}
		return updatePhases(overview, "client")
	}
	marker := func(task, name string) string {
		content, _ := os.ReadFile(filepath.Join(markers, task, name))
		return string(content)
	}
	// The fixture provider asks for an approval in every turn, and the gateway may
	// send follow-up prompts, so approvals are answered until the client is idle.
	answered := map[string]bool{}
	approve := func(task string) {
		approvals, err := operator.ConversationApprovals(ctx, project)
		if err != nil {
			return
		}
		for _, approval := range approvals {
			if approval.TaskID != task || answered[approval.Event.ID] {
				continue
			}
			if operator.Enqueue(ctx, project, approval.Event.ConversationID, uuid.NewString(), conversation.Command{Kind: "permission", PermissionEventID: approval.Event.ID, OptionID: "reject"}) == nil {
				answered[approval.Event.ID] = true
			}
		}
	}

	oldBuild, newBuild := digestFile(t, release.oldCLI), digestFile(t, release.newCLI)
	waitFor("old client did not start", func() bool { return runningBuild() == oldBuild })
	task, err := operator.CreateTask(ctx, project, gatewayclient.TaskCreateInput{Title: "Task held at approval across an update"})
	if err != nil {
		t.Fatal(err)
	}
	waitFor("task did not reach the provider", func() bool { return marker(task.ID, "prompts") == "prompt\n" })

	// The server setting is off: several check intervals pass and nothing happens.
	time.Sleep(8 * time.Second)
	if got := phases(); got != "" || installedTag(cli) != autoUpdateOld || runningBuild() != oldBuild {
		t.Fatalf("auto update acted while the server setting is off: reports %q, installed %s", got, installedTag(cli))
	}
	if _, err := os.Stat(filepath.Join(cache, "amux", "updates")); !os.IsNotExist(err) {
		t.Fatalf("a release was downloaded while the server setting is off: %v", err)
	}

	// Keep the provider turn open while the client observes the enabled policy.
	stopGateway()
	stopGateway = startGateway(true)
	waitFor("client did not report its version", func() bool { return phases() == "running" })
	time.Sleep(12 * time.Second)
	if got := phases(); got != "running" || runningBuild() != oldBuild || installedTag(cli) != autoUpdateOld {
		t.Fatalf("client restarted during a provider turn: reports %q, installed %s", got, installedTag(cli))
	}
	if marker(task.ID, "closed") != "" || marker(task.ID, "resumed") != "" {
		t.Fatal("provider session was closed during its turn")
	}

	// The turn ends; the client restarts on the installed version by itself
	// and resumes the same provider session for the same task conversation.
	waitFor("client did not restart on the installed version", func() bool {
		approve(task.ID)
		return runningBuild() == newBuild
	})
	waitFor("restart was not reported", func() bool { return phases() == "running attempt installed restarting restarted" })
	if runtime.GOOS == "windows" {
		// Windows starts a new process; the old one must have ended cleanly.
		select {
		case err := <-firstExit:
			if err != nil {
				t.Fatalf("old client exit: %v", err)
			}
		case <-ctx.Done():
			t.Fatal("old client did not exit")
		}
	}
	prompts := strings.Count(marker(task.ID, "prompts"), "prompt")
	if err := operator.Enqueue(ctx, project, task.ID, uuid.NewString(), conversation.Command{Kind: "prompt", Text: "Continue after the update"}); err != nil {
		t.Fatal(err)
	}
	waitFor("provider session was not resumed", func() bool { return marker(task.ID, "resumed") == "native-headless" })
	waitFor("resumed conversation did not take the next prompt", func() bool {
		approve(task.ID)
		return strings.Count(marker(task.ID, "prompts"), "prompt") > prompts
	})
	approve(task.ID)
	if _, err := operator.TaskUpdate(ctx, project, task.ID, storage.TaskWorkflowUpdate{Status: "done"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	overview, err := operator.Updates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var installation update.Status
	for _, status := range overview.Installations {
		if status.Role == "client" {
			installation = status
		}
	}
	if installation.Phase != update.PhaseRestarted || installation.From != autoUpdateOld || installation.To != autoUpdateNew {
		t.Fatalf("client installation = %+v in %+v", installation, overview)
	}
}

func digestFile(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return digestOf(content)
}
