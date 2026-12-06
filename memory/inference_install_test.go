package memory

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func installFixtureAsset(name string, b []byte) inferenceAsset {
	return inferenceAsset{Name: name, Size: int64(len(b)), SHA256: fmt.Sprintf("%x", sha256.Sum256(b))}
}

func TestInstallInferenceAssetsRetryAndIntegrity(t *testing.T) {
	members := map[string][]byte{"runtimes/linux-x64/native/libonnxruntime.so": []byte("runtime"), "LICENSE": []byte("mit"), "ThirdPartyNotices.txt": []byte("notices")}
	var archive bytes.Buffer
	z := zip.NewWriter(&archive)
	for name, data := range members {
		w, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	modelA, modelB := []byte("model a"), []byte("model b")
	files := map[string][]byte{"/a": modelA, "/b": modelB, "/runtime": archive.Bytes()}
	var mu sync.Mutex
	counts := map[string]int{}
	interrupted := true
	tampered := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		counts[r.URL.Path]++
		data := files[r.URL.Path]
		broken := r.URL.Path == "/b" && interrupted
		bad := r.URL.Path == "/b" && tampered
		mu.Unlock()
		if broken {
			w.Header().Set("Content-Length", fmt.Sprint(len(data)))
			_, _ = w.Write(data[:2])
			return
		}
		if bad {
			_, _ = w.Write([]byte("corrupt"))
			return
		}
		_, _ = w.Write(data)
	}))
	defer server.Close()
	a := installFixtureAsset("minilm/model.onnx", modelA)
	a.URL = server.URL + "/a"
	b := installFixtureAsset("jina/model.onnx", modelB)
	b.URL = server.URL + "/b"
	pkg := installFixtureAsset("ort.nupkg", archive.Bytes())
	pkg.URL = server.URL + "/runtime"
	manifest := inferenceAssetManifest{Assets: []inferenceAsset{a, b, pkg}, Libraries: map[string][]inferenceAsset{"test": {installFixtureAsset("runtimes/linux-x64/native/libonnxruntime.so", members["runtimes/linux-x64/native/libonnxruntime.so"])}}, Notices: []inferenceAsset{installFixtureAsset("LICENSE", members["LICENSE"]), installFixtureAsset("ThirdPartyNotices.txt", members["ThirdPartyNotices.txt"])}}
	root := t.TempDir()
	ctx := context.Background()
	var progress bytes.Buffer
	if err := installInferenceAssets(ctx, root, &progress, manifest, server.Client(), "test"); err == nil {
		t.Fatal("interrupted download succeeded")
	}
	if got, err := os.ReadFile(filepath.Join(root, "minilm", "model.onnx")); err != nil || !bytes.Equal(got, modelA) {
		t.Fatalf("completed asset changed: %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(root, "jina", "model.onnx")); !os.IsNotExist(err) {
		t.Fatalf("partial asset published: %v", err)
	}
	if entries, err := os.ReadDir(filepath.Join(root, "jina")); err != nil || len(entries) != 0 {
		t.Fatalf("interrupted temporary files remain: %v, %v", entries, err)
	}
	mu.Lock()
	interrupted = false
	tampered = true
	mu.Unlock()
	if err := installInferenceAssets(ctx, root, &progress, manifest, server.Client(), "test"); err == nil || !strings.Contains(err.Error(), "verification") {
		t.Fatalf("tampered download: %v", err)
	}
	mu.Lock()
	tampered = false
	mu.Unlock()
	if err := installInferenceAssets(ctx, root, &progress, manifest, server.Client(), "test"); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string][]byte{"runtime/libonnxruntime.so": members["runtimes/linux-x64/native/libonnxruntime.so"], "runtime/LICENSE": members["LICENSE"], "runtime/ThirdPartyNotices.txt": members["ThirdPartyNotices.txt"], "models/LICENSE": inferenceModelLicense} {
		got, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s=%q %v", name, got, err)
		}
	}
	if !strings.Contains(progress.String(), "installed") {
		t.Fatal("no progress")
	}
	if !strings.Contains(progress.String(), "downloading minilm/model.onnx (7 bytes)") {
		t.Fatalf("missing download start: %q", progress.String())
	}
	notice, err := os.ReadFile(filepath.Join(root, "models", "NOTICE.txt"))
	if err != nil || !strings.Contains(string(notice), a.URL) || !strings.Contains(string(notice), b.URL) {
		t.Fatalf("model notice does not use manifest sources: %q, %v", notice, err)
	}
	mu.Lock()
	before := counts["/a"] + counts["/b"] + counts["/runtime"]
	mu.Unlock()
	if err := installInferenceAssets(ctx, root, io.Discard, manifest, server.Client(), "test"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	after := counts["/a"] + counts["/b"] + counts["/runtime"]
	aRequests := counts["/a"]
	mu.Unlock()
	if after != before || aRequests != 1 {
		t.Fatalf("valid files redownloaded: before=%d after=%d a=%d", before, after, aRequests)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := installInferenceAssets(canceled, root, io.Discard, manifest, server.Client(), "test"); err != context.Canceled {
		t.Fatalf("canceled install: %v", err)
	}
}

type failingInferenceProgress struct{}

func (failingInferenceProgress) Write([]byte) (int, error) {
	return 0, fmt.Errorf("progress unavailable")
}

func TestInstallInferenceProgressFailureStopsDownload(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
	defer server.Close()
	asset := installFixtureAsset("minilm/model.onnx", []byte("model"))
	asset.URL = server.URL
	err := inferenceDownload(context.Background(), server.Client(), filepath.Join(t.TempDir(), "model"), asset, failingInferenceProgress{})
	if err == nil || !strings.Contains(err.Error(), "progress unavailable") {
		t.Fatalf("progress error: %v", err)
	}
	if requests.Load() != 0 {
		t.Fatalf("sent %d requests after progress failed", requests.Load())
	}
}

func TestInstallInferenceRejectsCorruptArchiveAndKeepsExistingFile(t *testing.T) {
	var data bytes.Buffer
	z := zip.NewWriter(&data)
	w, _ := z.Create("runtime.so")
	_, _ = w.Write([]byte("wrong"))
	_ = z.Close()
	pkg := installFixtureAsset("ort.nupkg", data.Bytes())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(data.Bytes()) }))
	defer server.Close()
	pkg.URL = server.URL
	lib := installFixtureAsset("runtime.so", []byte("right"))
	manifest := inferenceAssetManifest{Assets: []inferenceAsset{pkg}, Libraries: map[string][]inferenceAsset{"test": {lib}}}
	root := t.TempDir()
	path := filepath.Join(root, "runtime", "runtime.so")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("existing"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := installInferenceAssets(context.Background(), root, nil, manifest, server.Client(), "test"); err == nil {
		t.Fatal("bad archive member accepted")
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "existing" {
		t.Fatalf("previous file overwritten: %q %v", got, err)
	}
}

func TestInstallInferenceCancellationDuringDownload(t *testing.T) {
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000000")
		_, _ = w.Write([]byte("first"))
		w.(http.Flusher).Flush()
		close(started)
		<-r.Context().Done()
	}))
	defer server.Close()
	model := installFixtureAsset("minilm/model.onnx", bytes.Repeat([]byte("a"), 1000000))
	model.URL = server.URL
	manifest := inferenceAssetManifest{Assets: []inferenceAsset{model}, Libraries: map[string][]inferenceAsset{"test": {installFixtureAsset("runtime.so", []byte("runtime"))}}}
	root := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- installInferenceAssets(ctx, root, nil, manifest, server.Client(), "test") }()
	<-started
	cancel()
	if err := <-done; err == nil {
		t.Fatal("canceled download succeeded")
	}
	if _, err := os.Stat(filepath.Join(root, "minilm", "model.onnx")); !os.IsNotExist(err) {
		t.Fatalf("canceled download published file: %v", err)
	}
}
