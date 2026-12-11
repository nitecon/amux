//go:build inferenceproof

package memory

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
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
	"testing"
	"time"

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
