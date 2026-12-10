package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

func TestLinuxInstallerRetiresOnlyVerifiedHelpers(t *testing.T) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("Linux installer")
	}
	for _, modified := range []bool{false, true} {
		t.Run(fmt.Sprintf("modified=%v", modified), func(t *testing.T) {
			root := t.TempDir()
			home := filepath.Join(root, "home")
			install := filepath.Join(home, "amux")
			bin := filepath.Join(root, "bin")
			if err := os.MkdirAll(install, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(bin, 0700); err != nil {
				t.Fatal(err)
			}
			oldTools, oldMemory := []byte("old tools"), []byte("old memory")
			for name, data := range map[string][]byte{"agent-tools": oldTools, "memory": oldMemory, "notes.txt": []byte("keep")} {
				if err := os.WriteFile(filepath.Join(install, name), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			oldSums := fmt.Sprintf("%s  agent-tools\n%s  memory\n", digest(oldTools), digest(oldMemory))
			if err := os.WriteFile(filepath.Join(install, "SHA256SUMS"), []byte(oldSums), 0600); err != nil {
				t.Fatal(err)
			}
			if modified {
				if err := os.WriteFile(filepath.Join(install, "memory"), []byte("user modified"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			files := map[string][]byte{"amux": []byte("cli"), "amux-desktop": []byte("desktop"), "models.json": []byte("{}"), "LICENSE": []byte("license"), "BUILD.json": []byte("{}")}
			files["SHA256SUMS"] = []byte(fmt.Sprintf("%s  amux\n%s  amux-desktop\n", digest(files["amux"]), digest(files["amux-desktop"])))
			var archive bytes.Buffer
			if err := writeArchive(&archive, files, []string{"amux", "amux-desktop"}); err != nil {
				t.Fatal(err)
			}
			archivePath := filepath.Join(root, "archive.tar.gz")
			if err := os.WriteFile(archivePath, archive.Bytes(), 0600); err != nil {
				t.Fatal(err)
			}
			sums := filepath.Join(root, "sums")
			if err := os.WriteFile(sums, []byte(fmt.Sprintf("%s  amux-linux-x86_64-v9.9.9.tar.gz\n", digest(archive.Bytes()))), 0600); err != nil {
				t.Fatal(err)
			}
			fake := "#!/bin/sh\ncase \"$*\" in *url_effective*) printf '%s' 'https://github.com/nitecon/amux/releases/tag/v9.9.9';; *) while [ $# -gt 0 ]; do if [ \"$1\" = -o ]; then out=$2; shift 2; else url=$1; shift; fi; done; case $url in */SHA256SUMS) cp \"$FIXTURE_SUMS\" \"$out\";; *) cp \"$FIXTURE_ARCHIVE\" \"$out\";; esac;; esac\n"
			if err := os.WriteFile(filepath.Join(bin, "curl"), []byte(fake), 0700); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("sh", "../../install.sh")
			cmd.Env = append(os.Environ(), "HOME="+home, "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "FIXTURE_SUMS="+sums, "FIXTURE_ARCHIVE="+archivePath)
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("installer: %v\n%s", err, output)
			}
			if _, err := os.Stat(filepath.Join(install, "agent-tools")); !os.IsNotExist(err) {
				t.Fatalf("unchanged helper remains: %v", err)
			}
			memory, err := os.ReadFile(filepath.Join(install, "memory"))
			if modified && (err != nil || string(memory) != "user modified") {
				t.Fatalf("modified helper not preserved: %q %v", memory, err)
			}
			if !modified && !os.IsNotExist(err) {
				t.Fatalf("unchanged memory remains: %v", err)
			}
			if b, err := os.ReadFile(filepath.Join(install, "notes.txt")); err != nil || string(b) != "keep" {
				t.Fatalf("unrelated file: %q %v", b, err)
			}
		})
	}
}
