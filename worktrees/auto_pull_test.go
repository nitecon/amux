package worktrees

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nitecon/amux/config"
)

func TestParseRemoteDefaultBranch(t *testing.T) {
	tests := []struct {
		name   string
		output string
		want   string
	}{
		{name: "standard main", output: "ref: refs/heads/main\tHEAD\n0123456789abcdef\tHEAD\n", want: "main"},
		{name: "windows CRLF", output: "ref: refs/heads/develop\tHEAD\r\n0123456789abcdef\tHEAD\r\n", want: "develop"},
		{name: "slash in branch name", output: "ref: refs/heads/release/main\tHEAD\n", want: "release/main"},
		{name: "no symref", output: "0123456789abcdef\tHEAD\n", want: ""},
		{name: "empty output", output: "", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := parseRemoteDefaultBranch(tt.output); got != tt.want {
				t.Errorf("parseRemoteDefaultBranch(%q)\n Recv: %#v\n Want %#v", tt.output, got, tt.want)
			}
		})
	}
}

func TestAutoPullCheckoutDecisions(t *testing.T) {
	gitErr := errors.New("git exit 1")
	const (
		localTip  = "1111111111111111111111111111111111111111"
		remoteTip = "2222222222222222222222222222222222222222"
	)
	tests := []struct {
		name            string
		branch          string
		status          string
		status2         string
		originURL       string
		originErr       error
		lsRemote        string
		lsErr           error
		symref          string
		symrefErr       error
		head            string
		headErr         error
		remoteHead      string
		ahead           bool
		behind          bool
		linkedWorktree  bool
		inProgress      bool
		disableMidFetch bool
		wantPulled      bool
		wantSkip        string
		wantErr         bool
	}{
		{name: "linked worktree skips", branch: "main", linkedWorktree: true, wantSkip: "linked worktree"},
		{name: "detached HEAD skips", branch: "", wantSkip: "detached HEAD"},
		{name: "in-progress merge skips", branch: "main", inProgress: true, wantSkip: "git operation in progress"},
		{name: "dirty working tree skips", branch: "main", status: " M README.md", wantSkip: "dirty working tree"},
		{name: "untracked file skips", branch: "main", status: "?? notes.txt", wantSkip: "dirty working tree"},
		{name: "no origin remote skips", branch: "main", originErr: gitErr, wantSkip: "no origin remote"},
		{name: "not on default branch skips", branch: "feature", originURL: "https://example.test/repo.git", lsRemote: "ref: refs/heads/main\tHEAD\n", wantSkip: "not on default branch"},
		{name: "unknown default branch skips", branch: "main", originURL: "https://example.test/repo.git", lsRemote: "", symrefErr: gitErr, wantSkip: "default branch unknown"},
		{name: "fallback to origin/HEAD symref pulls", branch: "master", originURL: "https://example.test/repo.git", lsRemote: "", symref: "origin/master", head: localTip, remoteHead: remoteTip, behind: true, wantPulled: true},
		{name: "unborn branch skips", branch: "main", originURL: "https://example.test/repo.git", lsRemote: "ref: refs/heads/main\tHEAD\n", headErr: gitErr, wantSkip: "unborn branch"},
		{name: "already up to date skips", branch: "main", originURL: "https://example.test/repo.git", lsRemote: "ref: refs/heads/main\tHEAD\n", head: localTip, remoteHead: localTip, wantSkip: "up to date"},
		{name: "ahead of origin skips", branch: "main", originURL: "https://example.test/repo.git", lsRemote: "ref: refs/heads/main\tHEAD\n", head: localTip, remoteHead: remoteTip, ahead: true, wantSkip: "ahead of origin"},
		{name: "diverged from origin skips", branch: "main", originURL: "https://example.test/repo.git", lsRemote: "ref: refs/heads/main\tHEAD\n", head: localTip, remoteHead: remoteTip, wantSkip: "diverged from origin"},
		{name: "dirty during fetch skips before merge", branch: "main", status2: " M changed.go", originURL: "https://example.test/repo.git", lsRemote: "ref: refs/heads/main\tHEAD\n", head: localTip, remoteHead: remoteTip, behind: true, wantSkip: "dirty working tree"},
		{name: "disabled during fetch skips before merge", branch: "main", originURL: "https://example.test/repo.git", lsRemote: "ref: refs/heads/main\tHEAD\n", head: localTip, remoteHead: remoteTip, behind: true, disableMidFetch: true, wantSkip: "auto-pull disabled"},
		{name: "clean default branch behind origin pulls", branch: "main", originURL: "https://example.test/repo.git", lsRemote: "ref: refs/heads/main\tHEAD\n", head: localTip, remoteHead: remoteTip, behind: true, wantPulled: true},
		{name: "ls-remote failure returns error", branch: "main", originURL: "https://example.test/repo.git", lsErr: errors.New("network unreachable"), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			mergeMarker := filepath.Join(dir, "MERGE_HEAD")
			if tt.inProgress {
				if err := os.WriteFile(mergeMarker, []byte("deadbeef\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			statusCalls := 0
			merged := false
			allowed := true
			runner := func(_ context.Context, directory string, args ...string) (string, error) {
				if directory != dir {
					t.Fatalf("directory = %q, want %q", directory, dir)
				}
				cmd := strings.Join(args, " ")
				switch {
				case cmd == "branch --show-current":
					return tt.branch, nil
				case cmd == "rev-parse --path-format=absolute --git-dir --git-common-dir":
					if tt.linkedWorktree {
						return filepath.Join(dir, "worktrees", "linked") + "\n" + dir, nil
					}
					return dir + "\n" + dir, nil
				case cmd == "status --porcelain --untracked-files=normal":
					statusCalls++
					if statusCalls == 1 {
						return tt.status, nil
					}
					return tt.status2, nil
				case cmd == "remote get-url origin":
					return tt.originURL, tt.originErr
				case cmd == "ls-remote --symref origin HEAD":
					return tt.lsRemote, tt.lsErr
				case cmd == "symbolic-ref --quiet --short refs/remotes/origin/HEAD":
					return tt.symref, tt.symrefErr
				case cmd == "rev-parse --verify --quiet HEAD":
					return tt.head, tt.headErr
				case strings.HasPrefix(cmd, "fetch origin "):
					if tt.disableMidFetch {
						allowed = false
					}
					return "", nil
				case strings.HasPrefix(cmd, "rev-parse --verify refs/remotes/origin/"):
					return tt.remoteHead, nil
				case cmd == "merge-base --is-ancestor "+remoteTip+" "+localTip:
					if tt.ahead {
						return "", nil
					}
					return "", gitErr
				case cmd == "merge-base --is-ancestor "+localTip+" "+remoteTip:
					if tt.behind {
						return "", nil
					}
					return "", gitErr
				case cmd == "merge --ff-only --no-overwrite-ignore -- "+remoteTip:
					merged = true
					return "Fast-forward", nil
				default:
					t.Fatalf("unexpected git command: %q", cmd)
					return "", nil
				}
			}
			got, err := autoPullCheckout(t.Context(), dir, runner, func() bool { return allowed })
			if (err != nil) != tt.wantErr {
				t.Fatalf("autoPullCheckout() error\n Recv: %v\n Want err: %v", err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			if got.Pulled != tt.wantPulled || merged != tt.wantPulled || got.SkippedReason != tt.wantSkip {
				t.Errorf("autoPullCheckout()\n Recv: %+v (merged=%v)\n Want: pulled=%v skip=%q", got, merged, tt.wantPulled, tt.wantSkip)
			}
		})
	}
}

func TestAutoPullHostDirectoriesReachesEveryRepoAfterTimeouts(t *testing.T) {
	dirs := []string{"a-slow", "b-slow", "c-slow", "d-healthy"}
	var visited []string
	var pulled []string
	err := autoPullHostDirectories(t.Context(), dirs, 15*time.Millisecond, func() bool { return true }, func(repoCtx context.Context, directory string) (PullResult, error) {
		visited = append(visited, directory)
		if strings.HasSuffix(directory, "-slow") {
			<-repoCtx.Done()
			return PullResult{}, repoCtx.Err()
		}
		pulled = append(pulled, directory)
		return PullResult{Branch: "main", DefaultBranch: "main", Pulled: true}, nil
	})
	if err == nil {
		t.Fatal("expected joined timeout errors from slow repositories")
	}
	if !slices.Equal(visited, dirs) {
		t.Errorf("visited repositories\n Recv: %#v\n Want %#v", visited, dirs)
	}
	if !slices.Equal(pulled, []string{"d-healthy"}) {
		t.Errorf("pulled repositories\n Recv: %#v\n Want %#v", pulled, []string{"d-healthy"})
	}
}

func TestAutoPullRealGit(t *testing.T) {
	requireGitIntegration(t)
	tests := []struct {
		name              string
		defaultBranch     string
		prepareSeed       func(t *testing.T, seedDir string)
		prepare           func(t *testing.T, cloneDir, remoteDir string) (release func())
		wantPulled        bool
		wantSkip          string
		wantErr           bool
		wantUpstream      bool
		wantLocalContent  map[string]string
	}{
		{
			name:          "clean checkout on main pulls latest commit",
			defaultBranch: "main",
			wantPulled:    true,
			wantUpstream:  true,
		},
		{
			name:          "clean checkout on non-main default branch pulls",
			defaultBranch: "develop",
			wantPulled:    true,
			wantUpstream:  true,
		},
		{
			name:          "checkout on non-default branch does nothing",
			defaultBranch: "main",
			prepare: func(t *testing.T, cloneDir, _ string) func() {
				fixtureGit(t, cloneDir, "checkout", "-q", "-b", "feature/work")
				return nil
			},
			wantSkip: "not on default branch",
		},
		{
			name:          "detached HEAD does nothing",
			defaultBranch: "main",
			prepare: func(t *testing.T, cloneDir, _ string) func() {
				fixtureGit(t, cloneDir, "checkout", "-q", "--detach", "HEAD")
				return nil
			},
			wantSkip: "detached HEAD",
		},
		{
			name:          "unstaged modification prevents pull",
			defaultBranch: "main",
			prepare: func(t *testing.T, cloneDir, _ string) func() {
				if err := os.WriteFile(filepath.Join(cloneDir, "base.txt"), []byte("dirty\n"), 0600); err != nil {
					t.Fatal(err)
				}
				return nil
			},
			wantSkip: "dirty working tree",
		},
		{
			name:          "staged modification prevents pull",
			defaultBranch: "main",
			prepare: func(t *testing.T, cloneDir, _ string) func() {
				if err := os.WriteFile(filepath.Join(cloneDir, "staged.txt"), []byte("staged\n"), 0600); err != nil {
					t.Fatal(err)
				}
				fixtureGit(t, cloneDir, "add", "staged.txt")
				return nil
			},
			wantSkip: "dirty working tree",
		},
		{
			name:          "untracked file prevents pull",
			defaultBranch: "main",
			prepare: func(t *testing.T, cloneDir, _ string) func() {
				if err := os.WriteFile(filepath.Join(cloneDir, "untracked.txt"), []byte("local\n"), 0600); err != nil {
					t.Fatal(err)
				}
				return nil
			},
			wantSkip: "dirty working tree",
		},
		{
			name:          "untracked file prevents pull even when status.showUntrackedFiles is no",
			defaultBranch: "main",
			prepare: func(t *testing.T, cloneDir, _ string) func() {
				fixtureGit(t, cloneDir, "config", "status.showUntrackedFiles", "no")
				if err := os.WriteFile(filepath.Join(cloneDir, "untracked.txt"), []byte("local\n"), 0600); err != nil {
					t.Fatal(err)
				}
				return nil
			},
			wantSkip: "dirty working tree",
		},
		{
			name:          "ignored local file is not overwritten when upstream starts tracking it",
			defaultBranch: "main",
			prepareSeed: func(t *testing.T, seedDir string) {
				if err := os.WriteFile(filepath.Join(seedDir, "ignored.txt"), []byte("upstream-content\n"), 0600); err != nil {
					t.Fatal(err)
				}
				fixtureGit(t, seedDir, "add", "-f", "ignored.txt")
			},
			prepare: func(t *testing.T, cloneDir, _ string) func() {
				if err := os.WriteFile(filepath.Join(cloneDir, "ignored.txt"), []byte("user-secret-data\n"), 0600); err != nil {
					t.Fatal(err)
				}
				return nil
			},
			wantErr:          true,
			wantUpstream:     false,
			wantLocalContent: map[string]string{"ignored.txt": "user-secret-data\n"},
		},
		{
			name:          "diverged default branch is not merged",
			defaultBranch: "main",
			prepare: func(t *testing.T, cloneDir, _ string) func() {
				if err := os.WriteFile(filepath.Join(cloneDir, "local.txt"), []byte("local\n"), 0600); err != nil {
					t.Fatal(err)
				}
				fixtureGit(t, cloneDir, "add", "local.txt")
				fixtureGit(t, cloneDir, "commit", "-q", "-m", "local commit")
				return nil
			},
			wantSkip: "diverged from origin",
		},
		{
			name:          "locked checkout is skipped",
			defaultBranch: "main",
			prepare: func(t *testing.T, cloneDir, _ string) func() {
				lease, err := New(cloneDir).LockCheckout()
				if err != nil {
					t.Fatal(err)
				}
				return func() { _ = lease.Close() }
			},
			wantSkip: "checkout in use",
		},
		{
			name:          "repo without origin does nothing",
			defaultBranch: "main",
			prepare: func(t *testing.T, cloneDir, _ string) func() {
				fixtureGit(t, cloneDir, "remote", "remove", "origin")
				return nil
			},
			wantSkip: "no origin remote",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			remoteDir := filepath.Join(root, "origin.git")
			fixtureGit(t, root, "init", "--quiet", "--bare", "-b", tt.defaultBranch, remoteDir)

			seedDir := filepath.Join(root, "seed")
			fixtureGit(t, root, "clone", "--quiet", remoteDir, seedDir)
			fixtureGit(t, seedDir, "config", "user.name", "Fixture")
			fixtureGit(t, seedDir, "config", "user.email", "fixture@example.test")
			if err := os.WriteFile(filepath.Join(seedDir, ".gitignore"), []byte("ignored.txt\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(seedDir, "base.txt"), []byte("v1\n"), 0600); err != nil {
				t.Fatal(err)
			}
			fixtureGit(t, seedDir, "add", ".gitignore", "base.txt")
			fixtureGit(t, seedDir, "commit", "-q", "-m", "initial")
			fixtureGit(t, seedDir, "push", "-q", "-u", "origin", tt.defaultBranch)

			cloneDir := filepath.Join(root, "checkout")
			fixtureGit(t, root, "clone", "--quiet", remoteDir, cloneDir)
			fixtureGit(t, cloneDir, "config", "user.name", "Fixture")
			fixtureGit(t, cloneDir, "config", "user.email", "fixture@example.test")

			// Push a newer commit from seed to origin.
			if err := os.WriteFile(filepath.Join(seedDir, "upstream.txt"), []byte("v2\n"), 0600); err != nil {
				t.Fatal(err)
			}
			fixtureGit(t, seedDir, "add", "upstream.txt")
			if tt.prepareSeed != nil {
				tt.prepareSeed(t, seedDir)
			}
			fixtureGit(t, seedDir, "commit", "-q", "-m", "upstream update")
			fixtureGit(t, seedDir, "push", "-q", "origin", tt.defaultBranch)

			if tt.prepare != nil {
				if release := tt.prepare(t, cloneDir, remoteDir); release != nil {
					defer release()
				}
			}

			got, err := New(cloneDir).AutoPull(t.Context())
			if (err != nil) != tt.wantErr {
				t.Fatalf("AutoPull()\n Recv err: %v\n Want err: %v", err, tt.wantErr)
			}
			if !tt.wantErr && (got.Pulled != tt.wantPulled || got.SkippedReason != tt.wantSkip) {
				t.Errorf("AutoPull()\n Recv: %#v\n Want: pulled=%v skip=%q", got, tt.wantPulled, tt.wantSkip)
			}
			_, statErr := os.Stat(filepath.Join(cloneDir, "upstream.txt"))
			hasUpstream := statErr == nil
			if hasUpstream != tt.wantUpstream {
				t.Errorf("upstream.txt present\n Recv: %#v\n Want %#v", hasUpstream, tt.wantUpstream)
			}
			for relPath, wantBody := range tt.wantLocalContent {
				data, readErr := os.ReadFile(filepath.Join(cloneDir, relPath))
				if readErr != nil || string(data) != wantBody {
					t.Errorf("file %q\n Recv: %q (err=%v)\n Want %q", relPath, string(data), readErr, wantBody)
				}
			}
		})
	}
}

func TestAutoPullHostRespectsConfig(t *testing.T) {
	requireGitIntegration(t)
	off := false
	tests := []struct {
		name         string
		autoPull     *bool
		wantUpstream bool
	}{
		{name: "enabled by default", autoPull: nil, wantUpstream: true},
		{name: "disabled skips all repositories", autoPull: &off, wantUpstream: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			projectsDir := filepath.Join(root, "projects")
			if err := os.MkdirAll(projectsDir, 0700); err != nil {
				t.Fatal(err)
			}
			remoteDir := filepath.Join(root, "origin.git")
			fixtureGit(t, root, "init", "--quiet", "--bare", "-b", "main", remoteDir)

			seedDir := filepath.Join(root, "seed")
			fixtureGit(t, root, "clone", "--quiet", remoteDir, seedDir)
			fixtureGit(t, seedDir, "config", "user.name", "Fixture")
			fixtureGit(t, seedDir, "config", "user.email", "fixture@example.test")
			if err := os.WriteFile(filepath.Join(seedDir, "base.txt"), []byte("v1\n"), 0600); err != nil {
				t.Fatal(err)
			}
			fixtureGit(t, seedDir, "add", "base.txt")
			fixtureGit(t, seedDir, "commit", "-q", "-m", "initial")
			fixtureGit(t, seedDir, "push", "-q", "-u", "origin", "main")

			repoDir := filepath.Join(projectsDir, "demo")
			fixtureGit(t, projectsDir, "clone", "--quiet", remoteDir, repoDir)

			if err := os.WriteFile(filepath.Join(seedDir, "upstream.txt"), []byte("v2\n"), 0600); err != nil {
				t.Fatal(err)
			}
			fixtureGit(t, seedDir, "add", "upstream.txt")
			fixtureGit(t, seedDir, "commit", "-q", "-m", "update")
			fixtureGit(t, seedDir, "push", "-q", "origin", "main")

			cfgPath := filepath.Join(root, "config.yaml")
			cfg := config.Client{
				GatewayEndpoint:   "https://gateway.example",
				APIKeyEnv:         "GATEWAY_API_KEY",
				ProjectsDirectory: projectsDir,
				AutoPull:          tt.autoPull,
			}
			if err := config.SaveClient(cfgPath, cfg); err != nil {
				t.Fatal(err)
			}
			if err := config.LoadClient(cfgPath); err != nil {
				t.Fatal(err)
			}
			if err := AutoPullHost(t.Context()); err != nil {
				t.Fatalf("AutoPullHost()\n Recv: %v\n Want nil", err)
			}
			_, statErr := os.Stat(filepath.Join(repoDir, "upstream.txt"))
			if got := statErr == nil; got != tt.wantUpstream {
				t.Errorf("upstream.txt present\n Recv: %#v\n Want %#v", got, tt.wantUpstream)
			}
		})
	}
}

func TestAutoPullSkipsLinkedWorktree(t *testing.T) {
	requireGitIntegration(t)
	root := t.TempDir()
	remoteDir := filepath.Join(root, "origin.git")
	fixtureGit(t, root, "init", "--quiet", "--bare", "-b", "main", remoteDir)

	seedDir := filepath.Join(root, "seed")
	fixtureGit(t, root, "clone", "--quiet", remoteDir, seedDir)
	fixtureGit(t, seedDir, "config", "user.name", "Fixture")
	fixtureGit(t, seedDir, "config", "user.email", "fixture@example.test")
	if err := os.WriteFile(filepath.Join(seedDir, "base.txt"), []byte("v1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, seedDir, "add", "base.txt")
	fixtureGit(t, seedDir, "commit", "-q", "-m", "initial")
	fixtureGit(t, seedDir, "push", "-q", "-u", "origin", "main")

	mainDir := filepath.Join(root, "main-checkout")
	fixtureGit(t, root, "clone", "--quiet", remoteDir, mainDir)
	fixtureGit(t, mainDir, "checkout", "-q", "-b", "other")

	linkedDir := filepath.Join(root, "linked-worktree")
	fixtureGit(t, mainDir, "worktree", "add", "-q", linkedDir, "main")

	if err := os.WriteFile(filepath.Join(seedDir, "upstream.txt"), []byte("v2\n"), 0600); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, seedDir, "add", "upstream.txt")
	fixtureGit(t, seedDir, "commit", "-q", "-m", "upstream update")
	fixtureGit(t, seedDir, "push", "-q", "origin", "main")

	got, err := New(linkedDir).AutoPull(t.Context())
	if err != nil {
		t.Fatalf("AutoPull(linkedDir)\n Recv err: %v\n Want nil", err)
	}
	if got.Pulled || got.SkippedReason != "linked worktree" {
		t.Errorf("AutoPull(linkedDir)\n Recv: %#v\n Want pulled=false skip=%q", got, "linked worktree")
	}
	if _, err := os.Stat(filepath.Join(linkedDir, "upstream.txt")); !os.IsNotExist(err) {
		t.Errorf("linked worktree unexpectedly received upstream.txt (stat err=%v)", err)
	}
}
