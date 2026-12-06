//go:build inferenceproof

package memory

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

type inferenceOfflineTransport struct{}

func (inferenceOfflineTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, fmt.Errorf("unexpected inference network request")
}

func TestInferenceRuntime(t *testing.T) {
	var manifest proofManifest
	if err := json.Unmarshal(inferenceManifest, &manifest); err != nil {
		t.Fatal(err)
	}
	cache := os.Getenv("AMUX_INFERENCE_PROOF_CACHE")
	if cache == "" {
		cache = t.TempDir()
	}
	if !filepath.IsAbs(cache) {
		t.Fatal("asset cache must be absolute")
	}
	root := filepath.Join(t.TempDir(), "models-λ-漢字")
	for _, a := range manifest.Assets {
		src := proofDownload(t, cache, a)
		dest := filepath.Join(root, filepath.FromSlash(a.Name))
		if strings.HasSuffix(a.Name, ".nupkg") {
			dest = filepath.Join(root, "cache", filepath.Base(a.Name))
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(src, dest); err != nil {
			in, e := os.Open(src)
			if e != nil {
				t.Fatal(e)
			}
			out, e := os.Create(dest)
			if e != nil {
				in.Close()
				t.Fatal(e)
			}
			_, e = io.Copy(out, in)
			in.Close()
			if e != nil {
				out.Close()
				t.Fatal(e)
			}
			if e = out.Close(); e != nil {
				t.Fatal(e)
			}
		}
	}
	ctx := context.Background()
	var installManifest inferenceAssetManifest
	if err := json.Unmarshal(inferenceManifest, &installManifest); err != nil {
		t.Fatal(err)
	}
	if err := installInferenceAssets(ctx, root, io.Discard, installManifest, &http.Client{Transport: inferenceOfflineTransport{}}, runtime.GOOS+"/"+runtime.GOARCH); err != nil {
		t.Fatalf("offline warm-cache install: %v", err)
	}
	engine, err := openInference(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	for _, tc := range []struct{ text, golden string }{{"A feline rests comfortably on a warm bed.", "reference-embedding.hex"}, {"Café naïve résumé: 漢字, kittens sleep!", "reference-unicode.hex"}, {strings.Repeat("The cat sleeps. ", 400), "reference-long.hex"}} {
		v, err := engine.Embed(ctx, tc.text)
		if err != nil {
			t.Fatal(err)
		}
		proofGolden(t, tc.golden, v)
	}
	docs := []string{"A feline rests comfortably on a warm bed.", "A train crosses the bridge at sunrise.", "Kittens often nap for many hours each day."}
	for j := range docs {
		docs[j] += "\n\nAgent Memory/user\n\n" + docs[j]
	}
	got, err := engine.Rerank(ctx, "How do cats sleep?", docs)
	if err != nil {
		t.Fatal(err)
	}
	for j, x := range []float64{-0.7736261, -3.7150898, -1.9287102} {
		want := 1 / (1 + math.Exp(-x))
		if math.Abs(float64(got[j])-want) > 1e-4 {
			t.Fatalf("candidate score %d: got %g want %g", j, got[j], want)
		}
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := engine.Embed(canceled, "test"); err != context.Canceled {
		t.Fatalf("canceled embed: %v", err)
	}
	if _, err := openInference(canceled, root); err != context.Canceled {
		t.Fatalf("canceled environment wait: %v", err)
	}
	var wg sync.WaitGroup
	errors := make(chan error, 4)
	for j := 0; j < 4; j++ {
		wg.Add(1)
		go func() { defer wg.Done(); _, err := engine.Embed(ctx, "concurrent sample"); errors <- err }()
	}
	wg.Wait()
	close(errors)
	for err := range errors {
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := engine.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Embed(ctx, "closed"); err == nil {
		t.Fatal("closed engine accepted input")
	}
	if err := checkInference(ctx, root); err != nil {
		t.Fatalf("check installed inference: %v", err)
	}
}
