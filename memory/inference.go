package memory

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nitecon/amux/storage"
	tok "github.com/sugarme/tokenizer"
	"github.com/sugarme/tokenizer/normalizer"
	"github.com/sugarme/tokenizer/pretrained"
	ort "github.com/yalue/onnxruntime_go"
)

//go:embed testdata/inference/manifest.json
var inferenceManifest []byte

type inferenceAsset struct {
	Name, URL, SHA256 string
	Size              int64
}
type inferenceAssetManifest struct {
	Assets    []inferenceAsset
	Libraries map[string][]inferenceAsset
	Notices   []inferenceAsset
}

// InferenceAssetDirectory is the machine-local directory for pre-provisioned
// model, tokenizer and native runtime files. Opening inference never downloads.
func InferenceAssetDirectory() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".amux", "inference"), nil
}

func inferenceVerify(ctx context.Context, path string, asset inferenceAsset) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f, err := storage.OpenAsset(path)
	if err != nil {
		return fmt.Errorf("open inference asset %s: %w", path, err)
	}
	defer f.Close()
	h := sha256.New()
	buf := make([]byte, 128*1024)
	var n int64
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		read, err := f.Read(buf)
		if read > 0 {
			n += int64(read)
			_, _ = h.Write(buf[:read])
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("read inference asset %s: %w", path, err)
		}
	}
	if n != asset.Size || fmt.Sprintf("%x", h.Sum(nil)) != asset.SHA256 {
		return fmt.Errorf("inference asset %s failed size or SHA-256 verification", path)
	}
	return nil
}

// ORT's Go binding keeps a process-global environment and is not safe to
// initialize twice. One active inference instance owns that environment.
var inferenceEnvironment = make(chan struct{}, 1)

// ErrRerankUnavailable indicates that search opened without a usable reranker.
var ErrRerankUnavailable = errors.New("memory reranker unavailable")

// Inference owns the two native model sessions. Calls are serialized to bound
// native work and protect tokenizer/session state. Close waits for active work.
type Inference struct {
	gate                            chan struct{}
	closed                          bool
	embed, rerank                   *ort.DynamicAdvancedSession
	embedTokenizer, rerankTokenizer *tok.Tokenizer
	releaseLibrary                  func()
	rerankErr                       error
}

// OpenInference verifies and loads locally provisioned assets. Context can
// cancel verification and waiting for the process-global environment.
func OpenInference(ctx context.Context) (*Inference, error) {
	root, err := InferenceAssetDirectory()
	if err != nil {
		return nil, err
	}
	return openInference(ctx, root)
}

// CheckInference verifies the local assets and exercises both models without
// downloading assets or exposing model output.
func CheckInference(ctx context.Context) error {
	root, err := InferenceAssetDirectory()
	if err != nil {
		return err
	}
	return checkInference(ctx, root)
}

func checkInference(ctx context.Context, root string) (retErr error) {
	engine, err := openInference(ctx, root)
	if err != nil {
		return err
	}
	defer func() {
		if err := engine.Close(); retErr == nil {
			retErr = err
		}
	}()
	if _, err := engine.Embed(ctx, "memory readiness"); err != nil {
		return err
	}
	_, err = engine.Rerank(ctx, "memory readiness", []string{"readiness check"})
	return err
}

func openInference(ctx context.Context, root string) (_ *Inference, retErr error) {
	return openInferenceMode(ctx, root, true)
}

func openSearchInference(ctx context.Context) (*Inference, error) {
	root, err := InferenceAssetDirectory()
	if err != nil {
		return nil, err
	}
	return openInferenceMode(ctx, root, false)
}

func openInferenceMode(ctx context.Context, root string, requireRerank bool) (_ *Inference, retErr error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case inferenceEnvironment <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() {
		if retErr != nil {
			<-inferenceEnvironment
		}
	}()
	var manifest inferenceAssetManifest
	if err := json.Unmarshal(inferenceManifest, &manifest); err != nil {
		return nil, err
	}
	libraries := manifest.Libraries[runtime.GOOS+"/"+runtime.GOARCH]
	if len(libraries) == 0 {
		return nil, fmt.Errorf("memory inference unsupported on %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	paths := make(map[string]string)
	var rerankErr error
	for _, a := range manifest.Assets {
		if a.Name == "minilm/model.onnx" || a.Name == "minilm/tokenizer.json" || a.Name == "jina/model.onnx" || a.Name == "jina/tokenizer.json" {
			path := filepath.Join(root, filepath.FromSlash(a.Name))
			if err := inferenceVerify(ctx, path, a); err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				if requireRerank || !strings.HasPrefix(a.Name, "jina/") {
					return nil, err
				}
				if rerankErr == nil {
					rerankErr = err
				}
				continue
			}
			paths[a.Name] = path
		}
	}
	for _, name := range []string{"minilm/model.onnx", "minilm/tokenizer.json", "jina/model.onnx", "jina/tokenizer.json"} {
		if paths[name] == "" {
			if requireRerank || !strings.HasPrefix(name, "jina/") {
				return nil, fmt.Errorf("missing inference asset manifest entry %s", name)
			}
			if rerankErr == nil {
				rerankErr = fmt.Errorf("missing inference asset manifest entry %s", name)
			}
		}
	}
	var library string
	for _, a := range libraries {
		path := filepath.Join(root, "runtime", filepath.Base(a.Name))
		if err := inferenceVerify(ctx, path, a); err != nil {
			return nil, err
		}
		if library == "" {
			library = path
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	release, err := inferencePrepareLibrary(library)
	if err != nil {
		return nil, err
	}
	defer func() {
		if retErr != nil {
			release()
		}
	}()
	ort.SetSharedLibraryPath(library)
	if err := ort.InitializeEnvironment(); err != nil {
		return nil, fmt.Errorf("initialize ONNX Runtime: %w", err)
	}
	defer func() {
		if retErr != nil {
			_ = ort.DestroyEnvironment()
		}
	}()
	options, err := ort.NewSessionOptions()
	if err != nil {
		return nil, fmt.Errorf("create inference options: %w", err)
	}
	defer options.Destroy()
	if err := options.SetIntraOpNumThreads(2); err != nil {
		return nil, fmt.Errorf("set inference threads: %w", err)
	}
	if err := options.SetInterOpNumThreads(1); err != nil {
		return nil, fmt.Errorf("set inference threads: %w", err)
	}
	embed, err := ort.NewDynamicAdvancedSession(paths["minilm/model.onnx"], []string{"input_ids", "attention_mask", "token_type_ids"}, []string{"last_hidden_state"}, options)
	if err != nil {
		return nil, fmt.Errorf("open embedding model: %w", err)
	}
	defer func() {
		if retErr != nil {
			_ = embed.Destroy()
		}
	}()
	var rerank *ort.DynamicAdvancedSession
	defer func() {
		if retErr != nil && rerank != nil {
			_ = rerank.Destroy()
		}
	}()
	et, err := pretrained.FromFile(paths["minilm/tokenizer.json"])
	if err != nil {
		return nil, fmt.Errorf("open embedding tokenizer: %w", err)
	}
	et.WithNormalizer(normalizer.NewSequence([]normalizer.Normalizer{normalizer.NewNFD(), normalizer.NewBertNormalizer(true, true, true, true)}))
	et.WithTruncation(&tok.TruncationParams{MaxLength: 256, Strategy: tok.LongestFirst})
	var rt *tok.Tokenizer
	if rerankErr == nil {
		rerank, err = ort.NewDynamicAdvancedSession(paths["jina/model.onnx"], []string{"input_ids", "attention_mask"}, []string{"logits"}, options)
		if err != nil {
			rerankErr = fmt.Errorf("open reranking model: %w", err)
		}
	}
	if rerankErr == nil {
		rt, err = pretrained.FromFile(paths["jina/tokenizer.json"])
		if err != nil {
			rerankErr = fmt.Errorf("open reranking tokenizer: %w", err)
		}
	}
	if rerankErr != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if requireRerank {
			return nil, rerankErr
		}
		if rerank != nil {
			_ = rerank.Destroy()
			rerank = nil
		}
	} else {
		rt.WithTruncation(&tok.TruncationParams{MaxLength: 512, Strategy: tok.LongestFirst})
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return &Inference{gate: make(chan struct{}, 1), embed: embed, rerank: rerank, embedTokenizer: et, rerankTokenizer: rt, releaseLibrary: release, rerankErr: rerankErr}, nil
}

func (i *Inference) acquire(ctx context.Context) error {
	select {
	case i.gate <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	if i.closed {
		<-i.gate
		return fmt.Errorf("memory inference is closed")
	}
	if err := ctx.Err(); err != nil {
		<-i.gate
		return err
	}
	return nil
}

// Close releases the sessions and process-global runtime after ongoing work.
func (i *Inference) Close() error {
	i.gate <- struct{}{}
	defer func() { <-i.gate }()
	if i.closed {
		return nil
	}
	i.closed = true
	var e1 error
	if i.rerank != nil {
		e1 = i.rerank.Destroy()
	}
	e2 := i.embed.Destroy()
	e3 := ort.DestroyEnvironment()
	i.releaseLibrary()
	<-inferenceEnvironment
	if e1 != nil {
		return e1
	}
	if e2 != nil {
		return e2
	}
	return e3
}

func inferenceTensor(values []int, shape ...int64) (*ort.Tensor[int64], error) {
	data := make([]int64, len(values))
	for j, x := range values {
		data[j] = int64(x)
	}
	return ort.NewTensor(ort.NewShape(shape...), data)
}

func inferenceRun(session *ort.DynamicAdvancedSession, encoded *tok.Encoding, types bool) ([]float32, error) {
	vals := [][]int{encoded.GetIds(), encoded.GetAttentionMask()}
	if types {
		vals = append(vals, encoded.GetTypeIds())
	}
	inputs := make([]ort.Value, 0, len(vals))
	for _, v := range vals {
		t, err := inferenceTensor(v, 1, int64(len(v)))
		if err != nil {
			return nil, err
		}
		defer t.Destroy()
		inputs = append(inputs, t)
	}
	output := []ort.Value{nil}
	if err := session.Run(inputs, output); err != nil {
		return nil, err
	}
	defer output[0].Destroy()
	tensor, ok := output[0].(*ort.Tensor[float32])
	if !ok {
		return nil, fmt.Errorf("unexpected inference tensor type")
	}
	return append([]float32(nil), tensor.GetData()...), nil
}

// Embed returns the normalized MiniLM vector for text.
func (i *Inference) Embed(ctx context.Context, text string) ([]float32, error) {
	if err := i.acquire(ctx); err != nil {
		return nil, err
	}
	defer func() { <-i.gate }()
	e, err := i.embedTokenizer.EncodeSingle(text, true)
	if err != nil {
		return nil, err
	}
	raw, err := inferenceRun(i.embed, e, true)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(raw) != len(e.GetIds())*384 {
		return nil, fmt.Errorf("unexpected embedding tensor shape")
	}
	vector := make([]float32, 384)
	var count float32
	for j, m := range e.GetAttentionMask() {
		if m != 0 {
			count++
			for k := range vector {
				vector[k] += raw[j*384+k]
			}
		}
	}
	if count == 0 {
		return nil, fmt.Errorf("embedding has empty attention mask")
	}
	var norm float32
	for j := range vector {
		vector[j] /= count
		if math.IsNaN(float64(vector[j])) || math.IsInf(float64(vector[j]), 0) {
			return nil, fmt.Errorf("embedding contains non-finite values")
		}
		norm += vector[j] * vector[j]
	}
	if norm == 0 || math.IsInf(float64(norm), 0) {
		return nil, fmt.Errorf("embedding has invalid norm")
	}
	d := float32(math.Sqrt(float64(norm))) + 1e-12
	for j := range vector {
		vector[j] /= d
	}
	return vector, nil
}

// Rerank returns sigmoid-normalized Jina scores in the same order as documents.
// Documents are the caller's fully formatted reranking input.
func (i *Inference) Rerank(ctx context.Context, query string, documents []string) ([]float32, error) {
	if err := i.acquire(ctx); err != nil {
		return nil, err
	}
	defer func() { <-i.gate }()
	if i.rerankErr != nil {
		return nil, fmt.Errorf("%w: %v", ErrRerankUnavailable, i.rerankErr)
	}
	scores := make([]float32, len(documents))
	for j, document := range documents {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		e, err := i.rerankTokenizer.EncodePair(query, document, true)
		if err != nil {
			return nil, err
		}
		logits, err := inferenceRun(i.rerank, e, false)
		if err != nil {
			return nil, err
		}
		if len(logits) != 1 {
			return nil, fmt.Errorf("unexpected rerank tensor shape")
		}
		if math.IsNaN(float64(logits[0])) || math.IsInf(float64(logits[0]), 0) {
			return nil, fmt.Errorf("rerank contains non-finite values")
		}
		scores[j] = 1 / (1 + float32(math.Exp(float64(-logits[0]))))
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return scores, nil
}
