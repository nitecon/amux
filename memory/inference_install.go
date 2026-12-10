package memory

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/nitecon/amux/storage"
)

//go:embed testdata/inference/model-LICENSE
var inferenceModelLicense []byte

// InstallInferenceAssets explicitly provisions the pinned models, tokenizers,
// runtime and notices in InferenceAssetDirectory. It never runs at startup.
func InstallInferenceAssets(ctx context.Context, progress io.Writer) error {
	root, err := InferenceAssetDirectory()
	if err != nil {
		return err
	}
	var manifest inferenceAssetManifest
	if err := json.Unmarshal(inferenceManifest, &manifest); err != nil {
		return err
	}
	return installInferenceAssets(ctx, root, progress, manifest, &http.Client{Timeout: 20 * time.Minute}, runtime.GOOS+"/"+runtime.GOARCH)
}

func installInferenceAssets(ctx context.Context, root string, progress io.Writer, manifest inferenceAssetManifest, client *http.Client, platform string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	libs := manifest.Libraries[platform]
	if len(libs) == 0 {
		return fmt.Errorf("memory inference unsupported on %s", platform)
	}
	var archive inferenceAsset
	for _, a := range manifest.Assets {
		if strings.HasSuffix(a.Name, ".nupkg") {
			if archive.Name != "" {
				return fmt.Errorf("multiple runtime packages")
			}
			archive = a
			continue
		}
		path := filepath.Join(root, filepath.FromSlash(a.Name))
		if err := inferenceDownload(ctx, client, path, a, progress); err != nil {
			return err
		}
	}
	if archive.Name == "" {
		return fmt.Errorf("runtime package missing from manifest")
	}
	members := append(append([]inferenceAsset{}, libs...), manifest.Notices...)
	needed := false
	for _, a := range members {
		if err := ctx.Err(); err != nil {
			return err
		}
		if inferenceVerify(ctx, filepath.Join(root, "runtime", filepath.Base(a.Name)), a) != nil {
			needed = true
		}
	}
	if needed {
		packagePath := filepath.Join(root, "cache", filepath.Base(archive.Name))
		if err := inferenceDownload(ctx, client, packagePath, archive, progress); err != nil {
			return err
		}
		f, err := storage.OpenAsset(packagePath)
		if err != nil {
			return err
		}
		defer f.Close()
		z, err := zip.NewReader(f, archive.Size)
		if err != nil {
			return fmt.Errorf("open runtime archive: %w", err)
		}
		for _, a := range members {
			if err := ctx.Err(); err != nil {
				return err
			}
			path := filepath.Join(root, "runtime", filepath.Base(a.Name))
			if inferenceVerify(ctx, path, a) == nil {
				continue
			}
			var found *zip.File
			for _, file := range z.File {
				if file.Name == a.Name {
					if found != nil {
						return fmt.Errorf("duplicate runtime archive member %s", a.Name)
					}
					found = file
				}
			}
			if found == nil {
				return fmt.Errorf("runtime archive missing %s", a.Name)
			}
			if found.UncompressedSize64 != uint64(a.Size) || found.Mode()&(^os.ModePerm) != 0 {
				return fmt.Errorf("invalid runtime archive member %s", a.Name)
			}
			src, err := found.Open()
			if err != nil {
				return err
			}
			err = inferenceSaveVerified(ctx, path, a, src)
			closeErr := src.Close()
			if err != nil {
				return err
			}
			if closeErr != nil {
				return closeErr
			}
			if err := inferenceProgress(progress, "installed "+a.Name); err != nil {
				return err
			}
		}
	}
	// The embedded Apache-2.0 text accompanies both model artifacts. The model
	// notice identifies their pinned sources without relying on a moving URL.
	var modelNotice strings.Builder
	modelNotice.WriteString("Model cards declare Apache-2.0. Pinned model sources:\n")
	for _, asset := range manifest.Assets {
		if strings.HasSuffix(asset.Name, "/model.onnx") {
			fmt.Fprintln(&modelNotice, asset.URL)
		}
	}
	for _, f := range []struct {
		name string
		data []byte
	}{
		{"LICENSE", inferenceModelLicense},
		{"NOTICE.txt", []byte(modelNotice.String())},
	} {
		path := filepath.Join(root, "models", f.name)
		sum := sha256.Sum256(f.data)
		asset := inferenceAsset{Name: f.name, Size: int64(len(f.data)), SHA256: fmt.Sprintf("%x", sum)}
		if inferenceVerify(ctx, path, asset) == nil {
			continue
		}
		if err := inferenceSaveVerified(ctx, path, asset, strings.NewReader(string(f.data))); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func inferenceProgress(w io.Writer, message string) error {
	if w == nil {
		return nil
	}
	_, err := fmt.Fprintln(w, message)
	return err
}

func inferenceDownload(ctx context.Context, client *http.Client, path string, asset inferenceAsset, progress io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if inferenceVerify(ctx, path, asset) == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, asset.URL, nil)
	if err != nil {
		return err
	}
	if err := inferenceProgress(progress, fmt.Sprintf("downloading %s (%d bytes)", asset.Name, asset.Size)); err != nil {
		return err
	}
	resp, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("download inference asset %s: %w", asset.Name, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download inference asset %s: HTTP %d", asset.Name, resp.StatusCode)
	}
	if err := inferenceSaveVerified(ctx, path, asset, resp.Body); err != nil {
		return err
	}
	return inferenceProgress(progress, "installed "+asset.Name)
}

func inferenceSaveVerified(ctx context.Context, path string, asset inferenceAsset, src io.Reader) error {
	return storage.SaveAsset(ctx, path, func(dst io.Writer) error {
		hash := sha256.New()
		buf := make([]byte, 128*1024)
		var total int64
		limited := io.LimitReader(src, asset.Size+1)
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			n, err := limited.Read(buf)
			if n > 0 {
				total += int64(n)
				if _, e := dst.Write(buf[:n]); e != nil {
					return e
				}
				_, _ = hash.Write(buf[:n])
			}
			if err == io.EOF {
				break
			}
			if err != nil {
				return fmt.Errorf("read inference asset %s: %w", asset.Name, err)
			}
		}
		if total != asset.Size || fmt.Sprintf("%x", hash.Sum(nil)) != asset.SHA256 {
			return fmt.Errorf("inference asset %s failed size or SHA-256 verification", asset.Name)
		}
		return ctx.Err()
	})
}
