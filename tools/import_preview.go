package tools

import (
	"encoding/hex"
	"errors"
	"path/filepath"
	"strings"
)

// KnowledgeGitPreview summarizes a planned source import without content.
// CheckoutChecked remains false: apply validates the checkout and its state.
type KnowledgeGitPreview struct {
	SourceSHA256          string         `json:"source_sha256"`
	SourceNamespace       string         `json:"source_namespace"`
	SourceProject         string         `json:"source_project"`
	DestinationProject    string         `json:"destination_project"`
	Checkout              string         `json:"checkout"`
	Directory             string         `json:"directory"`
	SelectedResourceCount int            `json:"selected_resource_count"`
	RetainedVersionCount  int            `json:"retained_version_count"`
	Excluded              map[string]int `json:"excluded"`
	IntendedCommitCount   int            `json:"intended_commit_count"`
	CheckoutChecked       bool           `json:"checkout_checked"`
	CleanupReady          bool           `json:"cleanup_ready"`
}

// PreviewKnowledgeGit checks source and option shape without inspecting or
// mutating a checkout. Commit counts describe a fresh import, not a resume.
func PreviewKnowledgeGit(source KnowledgeSource, options KnowledgeGitImport) (KnowledgeGitPreview, error) {
	preview := KnowledgeGitPreview{}
	if err := validateKnowledgeGitOptions(source, options); err != nil {
		return preview, err
	}
	excluded := map[string]int{"derived_code": 0, "local_derived": 0, "external_reference": 0}
	_, steps, err := knowledgeGitPlan(source, options.SourceProject, excluded)
	if err != nil {
		return preview, err
	}
	resources := map[int64]bool{}
	for _, step := range steps {
		resources[step.id] = true
	}
	return KnowledgeGitPreview{SourceSHA256: source.SHA256, SourceNamespace: options.SourceNamespace, SourceProject: options.SourceProject, DestinationProject: options.DestinationProject, Checkout: options.Checkout, Directory: options.Directory, SelectedResourceCount: len(resources), RetainedVersionCount: len(steps) - len(resources), Excluded: excluded, IntendedCommitCount: len(steps) + 1}, nil
}

func validateKnowledgeGitOptions(source KnowledgeSource, options KnowledgeGitImport) error {
	if strings.TrimSpace(options.SourceNamespace) == "" || strings.TrimSpace(options.DestinationProject) == "" || strings.TrimSpace(options.Checkout) == "" || strings.EqualFold(strings.TrimSpace(options.SourceProject), "__global__") || strings.EqualFold(strings.TrimSpace(options.DestinationProject), "__global__") {
		return errors.New("explicit source namespace, non-global destination project and checkout are required")
	}
	if len(source.SHA256) != 64 {
		return errors.New("knowledge source fingerprint must be a SHA-256 hex digest")
	}
	if _, err := hex.DecodeString(source.SHA256); err != nil {
		return errors.New("knowledge source fingerprint must be a SHA-256 hex digest")
	}
	directory := filepath.FromSlash(options.Directory)
	if filepath.IsAbs(directory) || directory == "" || filepath.Clean(directory) != directory || directory == "." || directory == ".." || strings.HasPrefix(directory, ".."+string(filepath.Separator)) {
		return errors.New("knowledge destination must be a clean relative directory")
	}
	for _, component := range strings.Split(filepath.ToSlash(directory), "/") {
		if strings.EqualFold(component, ".git") {
			return errors.New("knowledge destination cannot be inside .git")
		}
	}
	return nil
}
