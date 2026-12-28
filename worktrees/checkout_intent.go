package worktrees

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
)

// checkoutIntent is written under the existing execution lease before Git can
// create the worktree. A matching Git lock proves which worktree it created.
type checkoutIntent struct {
	Repository string `json:"repository"`
	Path       string `json:"path"`
	Branch     string `json:"branch"`
	Base       string `json:"base"`
	Head       string `json:"head"`
	Nonce      string `json:"nonce"`
}

const maxCheckoutIntentBytes = 256 * 1024

func readCheckoutIntent(lease *os.File) (*checkoutIntent, error) {
	data, err := storage.ReadLockedFile(lease, maxCheckoutIntentBytes)
	if err != nil || len(data) == 0 {
		return nil, err
	}
	var intent checkoutIntent
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&intent); err != nil {
		return nil, fmt.Errorf("invalid checkout creation intent: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return nil, errors.New("invalid checkout creation intent")
	}
	id, err := uuid.Parse(intent.Nonce)
	if err != nil || id == uuid.Nil || id.String() != intent.Nonce || !validCommit(intent.Base) || !validCommit(intent.Head) {
		return nil, errors.New("invalid checkout creation intent")
	}
	return &intent, nil
}

func writeCheckoutIntent(lease *os.File, intent checkoutIntent) error {
	data, err := json.Marshal(intent)
	if err != nil {
		return err
	}
	if len(data) > maxCheckoutIntentBytes {
		return errors.New("checkout creation intent is too large")
	}
	return storage.WriteLockedFile(lease, data)
}

func (w *Worktrees) finishCheckoutIntent(ctx context.Context, directory, path string, lease *os.File, intent checkoutIntent) error {
	locked, err := w.checkoutIntentLock(ctx, path, intent)
	if err != nil {
		return err
	}
	if locked {
		if _, err := w.gitValue(ctx, directory, "worktree", "unlock", path); err != nil {
			return fmt.Errorf("unlock created task worktree: %w", err)
		}
	}
	if err := storage.WriteLockedFile(lease, nil); err != nil {
		return fmt.Errorf("clear checkout creation intent: %w", err)
	}
	return nil
}

func (w *Worktrees) checkoutIntentBinding(ctx context.Context, directory, path, branch string) (checkoutIntent, error) {
	repository, err := w.commonGitDirectory(ctx, directory)
	if err != nil {
		return checkoutIntent{}, err
	}
	parent, err := projectid.CanonicalDirectory(filepath.Dir(path))
	if err != nil {
		return checkoutIntent{}, err
	}
	return checkoutIntent{Repository: repository, Path: filepath.Join(parent, filepath.Base(path)), Branch: branch}, nil
}

func (intent checkoutIntent) matches(binding checkoutIntent) bool {
	return intent.Repository == binding.Repository && intent.Path == binding.Path && intent.Branch == binding.Branch
}

// checkoutIntentLock checks Git's own creation-time lock. An independently
// created worktree cannot be adopted based on a stale reservation alone.
func (w *Worktrees) checkoutIntentLock(ctx context.Context, path string, intent checkoutIntent) (bool, error) {
	actual, err := projectid.CanonicalDirectory(path)
	if err != nil || actual != intent.Path {
		return false, errors.New("checkout creation intent does not match the actual path")
	}
	gitDir, err := w.gitValue(ctx, path, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return false, err
	}
	gitDir, err = projectid.CanonicalDirectory(gitDir)
	if err != nil || !filepathWithin(filepath.Join(intent.Repository, "worktrees"), gitDir) {
		return false, errors.New("checkout creation intent has an unexpected Git directory")
	}
	lockPath := filepath.Join(gitDir, "locked")
	before, err := os.Lstat(lockPath)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil || !before.Mode().IsRegular() {
		return false, errors.New("invalid checkout creation Git lock")
	}
	file, err := storage.OpenAsset(lockPath)
	if err != nil {
		return false, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(before, opened) {
		return false, errors.New("checkout creation Git lock changed")
	}
	data, err := io.ReadAll(io.LimitReader(file, 257))
	if err != nil || len(data) > 256 {
		return false, errors.New("invalid checkout creation Git lock")
	}
	if strings.TrimRight(string(data), "\r\n") != "amux:"+intent.Nonce {
		return false, errors.New("checkout creation Git lock does not match intent")
	}
	return true, nil
}
