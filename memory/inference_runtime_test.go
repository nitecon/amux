//go:build inferenceproof

package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/nitecon/amux/storage"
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
	workerErrors := make(chan error, 4)
	for j := 0; j < 4; j++ {
		wg.Add(1)
		go func() { defer wg.Done(); _, err := engine.Embed(ctx, "concurrent sample"); workerErrors <- err }()
	}
	wg.Wait()
	close(workerErrors)
	for err := range workerErrors {
		if err != nil {
			t.Fatal(err)
		}
	}
	testReferenceHybrid(t, ctx, engine)
	store := searchFixtureStore(t)
	insertSearchFixture(t, store, "feline", "alpha", "A feline rests comfortably on a warm bed.", 1)
	insertSearchFixture(t, store, "train", "alpha", "A train crosses the bridge at sunrise.", 2)
	insertSearchFixture(t, store, "kittens", "alpha", "Kittens often nap for many hours each day.", 3)
	if rebuilt, err := rebuildSearchWithModel(ctx, store, "alpha", engine); err != nil || rebuilt.Indexed != 3 {
		t.Fatalf("real-model rebuild: %+v %v", rebuilt, err)
	}
	for _, enabled := range []bool{false, true} {
		response, err := hybridSearchWithModel(ctx, store, "alpha", RetrievalRequest{Query: "cats sleep", Limit: 3, Rerank: &enabled}, engine)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, result := range response.Results {
			ids = append(ids, result.Memory.ID)
		}
		want := []string{"kittens", "feline", "train"}
		if enabled {
			want = []string{"feline", "kittens", "train"}
		}
		if !reflect.DeepEqual(ids, want) {
			t.Errorf("real-model search rerank=%v: %v", enabled, ids)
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
	// Remove only this fixture's link, leaving the verified shared cache intact.
	if err := os.Remove(filepath.Join(root, "jina", "tokenizer.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := openInference(ctx, root); err == nil {
		t.Fatal("strict inference accepted missing reranker")
	}
	if err := checkInference(ctx, root); err == nil {
		t.Fatal("strict readiness accepted missing reranker")
	}
	search, err := openInferenceMode(ctx, root, false)
	if err != nil {
		t.Fatalf("open search without reranker: %v", err)
	}
	v, err := search.Embed(ctx, "A feline rests comfortably on a warm bed.")
	if err != nil {
		t.Fatal(err)
	}
	proofGolden(t, "reference-embedding.hex", v)
	if _, err := search.Rerank(ctx, "query", []string{"document"}); !errors.Is(err, ErrRerankUnavailable) {
		t.Fatalf("missing reranker error: %v", err)
	}
	enabled := true
	response, err := hybridSearchWithModel(ctx, store, "alpha", RetrievalRequest{Query: "cats sleep", Limit: 3, Rerank: &enabled}, search)
	if err != nil {
		t.Fatal(err)
	}
	var fallbackIDs []string
	for _, result := range response.Results {
		fallbackIDs = append(fallbackIDs, result.Memory.ID)
	}
	if !reflect.DeepEqual(fallbackIDs, []string{"kittens", "feline", "train"}) {
		t.Fatalf("search without reranker: %v", fallbackIDs)
	}
	if err := search.Close(); err != nil {
		t.Fatal(err)
	}
	// The optional instance must release the process-global environment.
	search, err = openInferenceMode(ctx, root, false)
	if err != nil {
		t.Fatalf("reopen search inference: %v", err)
	}
	if err := search.Close(); err != nil {
		t.Fatal(err)
	}
}

// The golden was captured from a fresh, offline, isolated pinned CLI corpus;
// it compares the production retrieval path, not a duplicate implementation.
func testReferenceHybrid(t *testing.T, ctx context.Context, engine *Inference) {
	t.Helper()
	var fixture struct {
		Query            string
		Documents        []struct{ ID, Body, Title, ConceptType string }
		RerankOn         []string `json:"rerank_on"`
		RerankOff        []string `json:"rerank_off"`
		InvalidQuery     string   `json:"invalid_query"`
		InvalidRerankOff []string `json:"invalid_rerank_off"`
		Lifecycle        struct {
			StaleID      string   `json:"stale_id"`
			StaleAfter   string   `json:"stale_after"`
			DeprecatedID string   `json:"deprecated_id"`
			Results      []string `json:"results"`
		} `json:"lifecycle"`
	}
	data, err := os.ReadFile("testdata/inference/reference-hybrid.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	store := searchFixtureStore(t)
	for i, doc := range fixture.Documents {
		record := insertSearchFixture(t, store, doc.ID, "alpha", doc.Body, int64(i+1))
		record.Tags = []string{}
		title, err := json.Marshal(doc.Title)
		if err != nil {
			t.Fatal(err)
		}
		document := fmt.Sprintf("---\ntype: %s\ntitle: %s\n---\n%s", doc.ConceptType, title, doc.Body)
		record.OKF, err = json.Marshal(map[string]string{"document": document})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error { return tx.UpdateMemory(ctx, record) }); err != nil {
			t.Fatal(err)
		}
	}
	if rebuilt, err := rebuildSearchWithModel(ctx, store, "alpha", engine); err != nil || rebuilt.Indexed != len(fixture.Documents) {
		t.Fatalf("reference fixture rebuild: %+v %v", rebuilt, err)
	}
	for _, tc := range []struct {
		name, query string
		rerank      bool
		want        []string
	}{
		{"rerank-on", fixture.Query, true, fixture.RerankOn},
		{"rerank-off", fixture.Query, false, fixture.RerankOff},
		{"invalid-fts", fixture.InvalidQuery, false, fixture.InvalidRerankOff},
	} {
		result, err := hybridSearchWithModel(ctx, store, "alpha", RetrievalRequest{Query: tc.query, Limit: 10, Rerank: &tc.rerank}, engine)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		var ids []string
		for _, r := range result.Results {
			ids = append(ids, r.Memory.ID)
		}
		if !reflect.DeepEqual(ids, tc.want) {
			t.Errorf("%s: got %v; pinned reference %v", tc.name, ids, tc.want)
		}
	}
	for i, doc := range fixture.Documents {
		if doc.ID != fixture.Lifecycle.StaleID && doc.ID != fixture.Lifecycle.DeprecatedID {
			continue
		}
		title, err := json.Marshal(doc.Title)
		if err != nil {
			t.Fatal(err)
		}
		lifecycle := "status: deprecated\n"
		if doc.ID == fixture.Lifecycle.StaleID {
			lifecycle = fmt.Sprintf("status: stable\nstale_after: %q\n", fixture.Lifecycle.StaleAfter)
		}
		document := fmt.Sprintf("---\ntype: %s\ntitle: %s\n%s---\n%s", doc.ConceptType, title, lifecycle, doc.Body)
		okf, err := json.Marshal(map[string]string{"document": document})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
			record, found, err := tx.Memory(ctx, "alpha", doc.ID)
			if err != nil {
				return err
			}
			if !found {
				return fmt.Errorf("fixture memory %s missing", doc.ID)
			}
			record.ServerRevision = int64(len(fixture.Documents) + i + 1)
			record.OKF = okf
			return tx.UpdateMemory(ctx, record)
		}); err != nil {
			t.Fatal(err)
		}
	}
	if rebuilt, err := rebuildSearchWithModel(ctx, store, "alpha", engine); err != nil || rebuilt.Indexed != 2 {
		t.Fatalf("lifecycle fixture rebuild: %+v %v", rebuilt, err)
	}
	off := false
	result, err := hybridSearchWithModel(ctx, store, "alpha", RetrievalRequest{Query: fixture.InvalidQuery, Limit: 10, Rerank: &off}, engine)
	if err != nil {
		t.Fatal(err)
	}
	var lifecycleIDs []string
	for _, r := range result.Results {
		lifecycleIDs = append(lifecycleIDs, r.Memory.ID)
	}
	if !reflect.DeepEqual(lifecycleIDs, fixture.Lifecycle.Results) {
		t.Errorf("lifecycle: got %v; pinned reference %v", lifecycleIDs, fixture.Lifecycle.Results)
	}
}
