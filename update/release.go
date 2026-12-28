package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const repository = "nitecon/amux"
const maxReleaseBody = int64(512 << 20)

var versionPattern = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

// ManifestName is the release manifest shipped in every package and kept in the
// installation directory. It names every file the release installs, so an
// update, upgrade, or uninstall knows exactly which files belong to amux.
const ManifestName = "update.json"

// Build is the release manifest.
type Build struct {
	Revision      string `json:"revision"`
	Version       string `json:"version"`
	Tag           string `json:"tag"`
	Target        string `json:"target"`
	GoOS          string `json:"goos"`
	GoArch        string `json:"goarch"`
	CandidateOnly bool   `json:"candidate_only"`
	Files         []File `json:"files"`
}

// File is one installed file, relative to the installation directory. On macOS
// it is relative to the app's Contents directory, and the executable carries no
// hash because the app signature covers it.
type File struct {
	Path       string `json:"path"`
	SHA256     string `json:"sha256,omitempty"`
	Executable bool   `json:"executable,omitempty"`
}

type UpdateInfo struct {
	Available bool
	Version   string
	Revision  string
	Archive   string
}

type release struct {
	TagName         string         `json:"tag_name"`
	TargetCommitish string         `json:"target_commitish"`
	Draft           bool           `json:"draft"`
	Prerelease      bool           `json:"prerelease"`
	Assets          []releaseAsset `json:"assets"`
}

type releaseAsset struct {
	Name               string `json:"name"`
	Size               int64  `json:"size"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Digest             string `json:"digest"`
}

type stageMetadata struct {
	Tag    string `json:"tag"`
	Digest string `json:"digest"`
}

func target() (string, string, string, error) {
	cli := "amux"
	if runtime.GOOS == "windows" {
		cli += ".exe"
	}
	triple := map[string]string{
		"linux/amd64":   "x86_64-unknown-linux-gnu",
		"windows/amd64": "x86_64-pc-windows-msvc",
		"darwin/arm64":  "aarch64-apple-darwin",
	}[runtime.GOOS+"/"+runtime.GOARCH]
	if triple == "" {
		return "", "", "", fmt.Errorf("amux updates are not available for %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	prefix := map[string]string{
		"x86_64-unknown-linux-gnu": "amux-linux-x86_64",
		"x86_64-pc-windows-msvc":   "amux-windows-x86_64",
		"aarch64-apple-darwin":     "amux-macos-aarch64",
	}[triple]
	return triple, cli, prefix, nil
}

func archiveExtension(triple string) string {
	if triple == "x86_64-unknown-linux-gnu" {
		return ".tar.gz"
	}
	return ".zip"
}

func latestRelease(ctx context.Context) (release, error) {
	var latest release
	if err := getJSON(ctx, "https://api.github.com/repos/"+repository+"/releases/latest", &latest); err != nil {
		return release{}, err
	}
	if latest.Draft || latest.Prerelease || !versionPattern.MatchString(latest.TagName) {
		return release{}, errors.New("latest GitHub release is not a stable semantic version")
	}
	return latest, nil
}

func findReleaseAssets(latest release, prefix, triple string) (releaseAsset, releaseAsset, error) {
	archiveName := prefix + "-" + latest.TagName + archiveExtension(triple)
	var archive, sums releaseAsset
	for _, asset := range latest.Assets {
		switch asset.Name {
		case archiveName:
			archive = asset
		case "SHA256SUMS":
			sums = asset
		}
	}
	if archive.Name == "" || sums.Name == "" {
		return releaseAsset{}, releaseAsset{}, fmt.Errorf("release %s has no package for %s", latest.TagName, triple)
	}
	for _, asset := range []releaseAsset{archive, sums} {
		if asset.Size <= 0 || asset.Size > maxReleaseBody || !validDigest(asset.Digest) ||
			asset.BrowserDownloadURL != "https://github.com/"+repository+"/releases/download/"+latest.TagName+"/"+asset.Name {
			return releaseAsset{}, releaseAsset{}, fmt.Errorf("release asset %s lacks valid size, SHA-256 provenance, or GitHub URL", asset.Name)
		}
	}
	return archive, sums, nil
}

func readInstalled(dir string) (Build, error) {
	if bundle, ok := native.(bundleUpdater); ok {
		if app := bundle.AppBundle(dir); app != "" {
			dir = bundle.MetadataDir(app)
		}
	}
	return readBuild(dir)
}

func readBuild(dir string) (Build, error) {
	var build Build
	data, err := os.ReadFile(filepath.Join(dir, ManifestName))
	if err != nil {
		return build, err
	}
	if err := json.Unmarshal(data, &build); err != nil {
		return build, err
	}
	if !versionPattern.MatchString(build.Tag) || build.Version != strings.TrimPrefix(build.Tag, "v") {
		return build, errors.New("invalid " + ManifestName + " version")
	}
	seen := make(map[string]bool, len(build.Files))
	for _, file := range build.Files {
		key := strings.ToLower(file.Path)
		if file.Path == "" || file.Path != path.Clean(file.Path) || !filepath.IsLocal(filepath.FromSlash(file.Path)) ||
			strings.ContainsAny(file.Path, "\\:") || key == ManifestName || seen[key] {
			return build, fmt.Errorf("%s lists invalid file %q", ManifestName, file.Path)
		}
		seen[key] = true
	}
	return build, nil
}

// verifyInstalled checks that dir holds exactly what the manifest describes:
// every listed file is a regular file with the listed hash.
func verifyInstalled(dir string, build Build, cli string) error {
	triple, canonicalCLI, _, err := target()
	if err != nil {
		return err
	}
	if cli != native.LocalName(cli, canonicalCLI) || build.Target != triple || !revisionPattern.MatchString(build.Revision) {
		return errors.New("installed build platform or revision metadata differs")
	}
	root := dir
	bundle, hasBundle := native.(bundleUpdater)
	if hasBundle {
		app := bundle.AppBundle(dir)
		if app == "" {
			return errors.New("macOS updates require an amux app bundle")
		}
		if err := bundle.VerifyApp(app); err != nil {
			return err
		}
		root = filepath.Dir(dir)
	}
	executable := false
	for _, file := range build.Files {
		name := filepath.Join(root, filepath.FromSlash(file.Path))
		if !hasBundle && file.Path == canonicalCLI {
			name = filepath.Join(root, cli)
		}
		if name == filepath.Join(dir, cli) {
			executable = true
		}
		info, err := os.Lstat(name)
		if err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("%s is missing regular file %s", ManifestName, file.Path)
		}
		if file.SHA256 == "" && hasBundle && name == filepath.Join(dir, cli) {
			continue // The app signature covers the executable.
		}
		if actual, err := fileSHA256(name); err != nil || actual != file.SHA256 {
			return fmt.Errorf("%s does not match %s", file.Path, ManifestName)
		}
	}
	if !executable {
		return fmt.Errorf("%s does not list the amux executable", ManifestName)
	}
	return nil
}

// installedNames returns the manifest's files as they are named in a flat
// installation directory, followed by the manifest itself.
func installedNames(build Build, localCLI string) ([]string, error) {
	_, cli, _, err := target()
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(build.Files)+1)
	for _, file := range build.Files {
		if strings.Contains(file.Path, "/") {
			return nil, fmt.Errorf("%s lists %q outside the installation directory", ManifestName, file.Path)
		}
		if file.Path == cli {
			names = append(names, localCLI)
			continue
		}
		names = append(names, file.Path)
	}
	return append(names, ManifestName), nil
}

func getJSON(ctx context.Context, target string, output any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	response, err := (&http.Client{Timeout: 20 * time.Second}).Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("GitHub release lookup returned HTTP %d", response.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(output)
}

func downloadAsset(ctx context.Context, asset releaseAsset) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, asset.BrowserDownloadURL, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/octet-stream")
	client := &http.Client{
		Timeout: 2 * time.Minute,
		CheckRedirect: func(request *http.Request, via []*http.Request) error {
			host := request.URL.Hostname()
			if request.URL.Scheme != "https" || (host != "github.com" && host != "release-assets.githubusercontent.com" && host != "objects.githubusercontent.com") {
				return fmt.Errorf("release download redirected to an untrusted host")
			}
			return nil
		},
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || response.ContentLength > maxReleaseBody {
		return nil, fmt.Errorf("release asset %s returned HTTP %d or exceeded size limit", asset.Name, response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxReleaseBody+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) != asset.Size {
		return nil, fmt.Errorf("release asset %s size differs from GitHub metadata", asset.Name)
	}
	return body, nil
}

func validDigest(value string) bool {
	if !strings.HasPrefix(value, "sha256:") {
		return false
	}
	decoded, err := hex.DecodeString(strings.TrimPrefix(value, "sha256:"))
	return err == nil && len(decoded) == sha256.Size
}

func fileSHA256(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hasher := sha256.New()
	if _, err := io.Copy(hasher, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}

func compareVersions(left, right string) int {
	a, b := versionPattern.FindStringSubmatch(left), versionPattern.FindStringSubmatch(right)
	if a == nil || b == nil {
		return 0
	}
	for index := 1; index <= 3; index++ {
		av, _ := strconv.Atoi(a[index])
		bv, _ := strconv.Atoi(b[index])
		if av < bv {
			return -1
		}
		if av > bv {
			return 1
		}
	}
	return 0
}
