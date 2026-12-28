//go:build inferenceproof

package memory

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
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
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nitecon/amux/storage"
	tok "github.com/sugarme/tokenizer"
	"github.com/sugarme/tokenizer/normalizer"
	"github.com/sugarme/tokenizer/pretrained"
	ort "github.com/yalue/onnxruntime_go"
)

type proofAsset struct {
	Name, URL, SHA256 string
	Size              int64
}
type proofManifest struct {
	Assets    []proofAsset
	Libraries map[string][]proofAsset
}

func proofVerify(path string, a proofAsset) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return err
	}
	if n != a.Size || fmt.Sprintf("%x", h.Sum(nil)) != a.SHA256 {
		return fmt.Errorf("asset %s failed size or SHA-256 verification", a.Name)
	}
	return nil
}

func proofDownload(t *testing.T, dir string, a proofAsset) string {
	t.Helper()
	path := filepath.Join(dir, filepath.FromSlash(a.Name))
	if proofVerify(path, a) == nil {
		return path
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	resp, err := (&http.Client{Timeout: 15 * time.Minute}).Get(a.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("download %s: %s", a.Name, resp.Status)
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".download-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(f.Name())
	_, err = io.Copy(f, io.LimitReader(resp.Body, a.Size+1))
	if err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := proofVerify(f.Name(), a); err != nil {
		t.Fatal(err)
	}
	// Remove a corrupt cache entry before rename, including on Windows.
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.Rename(f.Name(), path); err != nil {
		t.Fatal(err)
	}
	return path
}

func proofLibrary(t *testing.T, archive, dir string, assets []proofAsset) string {
	t.Helper()
	z, err := zip.OpenReader(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	var library string
	for _, a := range assets {
		var found *zip.File
		for _, f := range z.File {
			if f.Name == a.Name {
				found = f
				break
			}
		}
		if found == nil {
			t.Fatalf("missing %s", a.Name)
		}
		src, err := found.Open()
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, filepath.Base(a.Name))
		dst, err := os.Create(path)
		if err != nil {
			src.Close()
			t.Fatal(err)
		}
		_, err = io.Copy(dst, io.LimitReader(src, a.Size+1))
		closeErr := dst.Close()
		src.Close()
		if err != nil {
			t.Fatal(err)
		}
		if closeErr != nil {
			t.Fatal(closeErr)
		}
		if err := proofVerify(path, a); err != nil {
			t.Fatal(err)
		}
		if library == "" {
			library = path
		}
	}
	return library
}

func proofRun(t *testing.T, s *ort.DynamicAdvancedSession, e *tok.Encoding, types bool) []float32 {
	t.Helper()
	vals := [][]int{e.GetIds(), e.GetAttentionMask()}
	if types {
		vals = append(vals, e.GetTypeIds())
	}
	inputs := make([]ort.Value, 0, len(vals))
	for _, xs := range vals {
		data := make([]int64, len(xs))
		for i, x := range xs {
			data[i] = int64(x)
		}
		tensor, err := ort.NewTensor(ort.NewShape(1, int64(len(data))), data)
		if err != nil {
			t.Fatal(err)
		}
		defer tensor.Destroy()
		inputs = append(inputs, tensor)
	}
	out := []ort.Value{nil}
	if err := s.Run(inputs, out); err != nil {
		t.Fatal(err)
	}
	defer out[0].Destroy()
	return append([]float32(nil), out[0].(*ort.Tensor[float32]).GetData()...)
}

func proofEmbedding(t *testing.T, s *ort.DynamicAdvancedSession, tokenizer *tok.Tokenizer, text string) (*tok.Encoding, []float32) {
	t.Helper()
	e, err := tokenizer.EncodeSingle(text, true)
	if err != nil {
		t.Fatal(err)
	}
	raw := proofRun(t, s, e, true)
	if len(raw) != len(e.GetIds())*384 {
		t.Fatalf("unexpected embedding shape: %d", len(raw))
	}
	v := make([]float32, 384)
	var count float32
	for i, m := range e.GetAttentionMask() {
		if m != 0 {
			count++
			for k := range v {
				v[k] += raw[i*384+k]
			}
		}
	}
	var norm float32
	for i := range v {
		v[i] /= count
		norm += v[i] * v[i]
	}
	d := float32(math.Sqrt(float64(norm))) + 1e-12
	for i := range v {
		v[i] /= d
	}
	return e, v
}

func proofGolden(t *testing.T, name string, got []float32) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "inference", name))
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := hex.DecodeString(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	if len(decoded) != 4*len(got) {
		t.Fatalf("%s has invalid length", name)
	}
	var maxDiff float64
	for i, v := range got {
		expected := math.Float32frombits(binary.LittleEndian.Uint32(decoded[4*i:]))
		diff := math.Abs(float64(v - expected))
		if math.IsNaN(diff) {
			t.Fatal("non-finite embedding")
		}
		maxDiff = math.Max(maxDiff, diff)
	}
	t.Logf("%s max absolute difference %.9g", name, maxDiff)
	if maxDiff > 1e-5 {
		t.Fatalf("%s differs from reference", name)
	}
}

func TestInferenceProof(t *testing.T) {
	t.Logf("platform=%s/%s Go=%s ONNX Runtime=1.18.1 API=18", runtime.GOOS, runtime.GOARCH, runtime.Version())
	home := t.TempDir()
	for _, key := range []string{"HOME", "USERPROFILE", "XDG_CACHE_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "AGENT_MEMORY_DIR", "AGENT_TOOLS_STATE_DIR"} {
		t.Setenv(key, home)
	}
	b, err := os.ReadFile(filepath.Join("testdata", "inference", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m proofManifest
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	libraries := m.Libraries[runtime.GOOS+"/"+runtime.GOARCH]
	if len(libraries) == 0 {
		t.Fatalf("unsupported proof platform %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	cache := os.Getenv("AMUX_INFERENCE_PROOF_CACHE")
	if cache == "" {
		cache = t.TempDir()
	}
	if !filepath.IsAbs(cache) {
		t.Fatal("AMUX_INFERENCE_PROOF_CACHE must be absolute")
	}
	paths := map[string]string{}
	for _, a := range m.Assets {
		paths[a.Name] = proofDownload(t, cache, a)
		t.Logf("verified %s sha256=%s", a.Name, a.SHA256)
	}
	library := proofLibrary(t, paths["ort-1.18.1.nupkg"], t.TempDir(), libraries)
	ort.SetSharedLibraryPath(library)
	if err := ort.InitializeEnvironment(); err != nil {
		t.Fatal(err)
	}
	defer ort.DestroyEnvironment()
	embed, err := ort.NewDynamicAdvancedSession(paths["minilm/model.onnx"], []string{"input_ids", "attention_mask", "token_type_ids"}, []string{"last_hidden_state"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer embed.Destroy()
	rerank, err := ort.NewDynamicAdvancedSession(paths["jina/model.onnx"], []string{"input_ids", "attention_mask"}, []string{"logits"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rerank.Destroy()
	et, err := pretrained.FromFile(paths["minilm/tokenizer.json"])
	if err != nil {
		t.Fatal(err)
	}
	et.WithNormalizer(normalizer.NewSequence([]normalizer.Normalizer{normalizer.NewNFD(), normalizer.NewBertNormalizer(true, true, true, true)}))
	et.WithTruncation(&tok.TruncationParams{MaxLength: 256, Strategy: tok.LongestFirst})
	rt, err := pretrained.FromFile(paths["jina/tokenizer.json"])
	if err != nil {
		t.Fatal(err)
	}
	rt.WithTruncation(&tok.TruncationParams{MaxLength: 512, Strategy: tok.LongestFirst})
	_, v := proofEmbedding(t, embed, et, "A feline rests comfortably on a warm bed.")
	proofGolden(t, "reference-embedding.hex", v)
	e, v := proofEmbedding(t, embed, et, "Café naïve résumé: 漢字, kittens sleep!")
	proofGolden(t, "reference-unicode.hex", v)
	if want := []int{101, 7668, 15743, 13746, 1024, 1904, 100, 1010, 18401, 2015, 3637, 999, 102}; !reflect.DeepEqual(e.GetIds(), want) {
		t.Fatalf("unicode token IDs: %v", e.GetIds())
	}
	e, v = proofEmbedding(t, embed, et, strings.Repeat("The cat sleeps. ", 400))
	proofGolden(t, "reference-long.hex", v)
	if len(e.GetIds()) != 256 {
		t.Fatalf("truncated token count: %d", len(e.GetIds()))
	}
	var ranking struct {
		Query, Project      string
		Documents           []string
		BoostedOrder        []int `json:"boosted_order"`
		NoProjectBoostOrder []int `json:"no_project_boost_order"`
	}
	fixture, err := os.ReadFile(filepath.Join("testdata", "inference", "ranking.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(fixture, &ranking); err != nil {
		t.Fatal(err)
	}
	docs := []string{"A feline rests comfortably on a warm bed.", "A train crosses the bridge at sunrise.", "Kittens often nap for many hours each day."}
	baseline := []float64{-0.7736261, -3.7150898, -1.9287102}
	if !reflect.DeepEqual(docs, ranking.Documents) {
		t.Fatal("ranking documents differ from scoring inputs")
	}
	logits := make([]float32, len(docs))
	pairs := make([]*tok.Encoding, len(docs))
	maxLen := 0
	for i, doc := range docs {
		e, err := rt.EncodePair(ranking.Query, doc+"\n\nAgent Memory/user\n\n"+doc, true)
		if err != nil {
			t.Fatal(err)
		}
		scores := proofRun(t, rerank, e, false)
		if len(scores) != 1 || math.IsNaN(float64(scores[0])) || math.Abs(float64(scores[0])-baseline[i]) > 1e-4 {
			t.Fatalf("candidate Jina logit %d: %v", i, scores)
		}
		logits[i] = scores[0]
		pairs[i] = e
		maxLen = max(maxLen, len(e.GetIds()))
		t.Logf("candidate Jina logit %d: %.7f", i, scores[0])
	}
	ids, masks := make([]int64, len(pairs)*maxLen), make([]int64, len(pairs)*maxLen)
	for i, pair := range pairs {
		for j, id := range pair.GetIds() {
			ids[i*maxLen+j] = int64(id)
			masks[i*maxLen+j] = int64(pair.GetAttentionMask()[j])
		}
	}
	idTensor, err := ort.NewTensor(ort.NewShape(int64(len(pairs)), int64(maxLen)), ids)
	if err != nil {
		t.Fatal(err)
	}
	defer idTensor.Destroy()
	maskTensor, err := ort.NewTensor(ort.NewShape(int64(len(pairs)), int64(maxLen)), masks)
	if err != nil {
		t.Fatal(err)
	}
	defer maskTensor.Destroy()
	output := []ort.Value{nil}
	if err := rerank.Run([]ort.Value{idTensor, maskTensor}, output); err != nil {
		t.Fatal(err)
	}
	defer output[0].Destroy()
	batch := output[0].(*ort.Tensor[float32]).GetData()
	if len(batch) != len(logits) {
		t.Fatalf("unexpected Jina batch length: %d", len(batch))
	}
	for i := range batch {
		if math.IsNaN(float64(batch[i])) || math.Abs(float64(batch[i]-logits[i])) > 1e-4 {
			t.Fatalf("Jina batch/single mismatch %d: %g / %g", i, batch[i], logits[i])
		}
	}
	order := []int{0, 1, 2}
	sort.SliceStable(order, func(i, j int) bool { return logits[order[i]] > logits[order[j]] })
	if !reflect.DeepEqual(order, ranking.BoostedOrder) {
		t.Fatalf("candidate reranker order %v, reference %v", order, ranking.BoostedOrder)
	}
	prior := make([]ScopedResult, len(ranking.NoProjectBoostOrder))
	for i, n := range ranking.NoProjectBoostOrder {
		prior[i] = ScopedResult{RankedResult: RankedResult{ID: fmt.Sprint(n), Score: 1 / (1 + float32(math.Exp(-float64(logits[n]))))}, ProjectIdent: ranking.Project}
	}
	noBoost := ApplyVisibilityAndBoosts(prior, SearchFilter{}, ScopeBoosts{ProjectFactor: 1, GlobalFactor: 1})
	boosted := ApplyVisibilityAndBoosts(prior, SearchFilter{}, DefaultScopeBoosts(ranking.Project))
	for i := range prior {
		if noBoost[i].ID != fmt.Sprint(ranking.NoProjectBoostOrder[i]) || boosted[i].ID != fmt.Sprint(ranking.BoostedOrder[i]) {
			t.Fatal("scope boost ordering differs from pinned reference")
		}
	}
	t.Log("Jina logits are candidate regression baselines, not independent reference scores; pinned CLI does not expose scores. macOS 12 execution is not established by current runners.")
}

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
	for _, tc := range []struct {
		name, query string
		rerank      bool
		want        []string
	}{
		{"rerank-on", fixture.Query, true, fixture.RerankOn},
		{"rerank-off", fixture.Query, false, fixture.RerankOff},
		{"invalid-fts", fixture.InvalidQuery, false, fixture.InvalidRerankOff},
	} {
		result, err := retrieveWithModel(ctx, store, "alpha", RetrievalRequest{Query: tc.query, Limit: 10, Rerank: &tc.rerank}, engine)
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
	off := false
	result, err := retrieveWithModel(ctx, store, "alpha", RetrievalRequest{Query: fixture.InvalidQuery, Limit: 10, Rerank: &off}, engine)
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
