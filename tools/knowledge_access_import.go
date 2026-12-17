package tools

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/nitecon/amux/storage"
)

type KnowledgeImportGateway interface {
	KnowledgeAccessGateway
	Projects(context.Context) ([]storage.ProjectOverview, error)
}

// KnowledgeImportReceipt separates completed Git writes from acknowledged count batches.
type KnowledgeImportReceipt struct {
	FilesImported      bool `json:"files_imported"`
	CountsImported     bool `json:"counts_imported"`
	CountContributions int  `json:"count_contributions"`
	CleanupReady       bool `json:"cleanup_ready"`
}

// ImportKnowledgeWithAccess imports a verified checkout and its aggregate access
// contributions. A failed batch can have an uncertain outcome; callers may
// explicitly rerun the same import, whose contributions are idempotent.
func ImportKnowledgeWithAccess(ctx context.Context, gateway KnowledgeImportGateway, source KnowledgeSource, options KnowledgeGitImport) (KnowledgeImportReceipt, error) {
	return importKnowledgeWithAccess(ctx, gateway, source, options, nativeKnowledgeImportRepository{})
}

func importKnowledgeWithAccess(ctx context.Context, gateway KnowledgeImportGateway, source KnowledgeSource, options KnowledgeGitImport, git knowledgeImportRepository) (KnowledgeImportReceipt, error) {
	var receipt KnowledgeImportReceipt
	if gateway == nil {
		return receipt, fmt.Errorf("knowledge import requires a gateway")
	}
	if err := validateKnowledgeGitOptions(source, options); err != nil {
		return receipt, err
	}
	projects, err := gateway.Projects(ctx)
	if err != nil {
		return receipt, fmt.Errorf("load destination projects: %w", err)
	}
	matches := 0
	for _, project := range projects {
		if project.Ident == options.DestinationProject {
			matches++
		}
	}
	if matches != 1 {
		return receipt, fmt.Errorf("destination project %q not found or ambiguous", options.DestinationProject)
	}
	if err := importKnowledgeGit(ctx, source, options, git); err != nil {
		return receipt, err
	}
	receipt.FilesImported = true
	catalog, err := LoadImportedKnowledge(ctx, options.Checkout, options.Directory, options.DestinationProject)
	if err != nil {
		return receipt, err
	}
	if catalog.SourceNamespace != options.SourceNamespace || catalog.SourceProject != options.SourceProject {
		return receipt, fmt.Errorf("imported knowledge source identity differs from selection")
	}
	var contributions []KnowledgeAccessContribution
	for _, item := range catalog.Resources {
		resource, err := importedSnapshotResource(item)
		if err != nil {
			return receipt, err
		}
		details, err := cardMetadata(&resource)
		if err != nil {
			return receipt, err
		}
		if details.historicalAccess == nil {
			continue
		}
		id, err := json.Marshal([]any{catalog.SourceProject, item.SourceID})
		if err != nil {
			return receipt, err
		}
		contributions = append(contributions, KnowledgeAccessContribution{ResourceURI: item.URI, SourceNamespace: catalog.SourceNamespace, SourceResourceID: string(id), AccessCount: *details.historicalAccess})
	}
	for start := 0; start < len(contributions); start += KnowledgeAccessLimit {
		end := min(start+KnowledgeAccessLimit, len(contributions))
		if err := ValidateKnowledgeAccessRequest(KnowledgeAccessRequest{Imports: contributions[start:end]}); err != nil {
			return receipt, err
		}
	}
	receipt.CountContributions, err = importKnowledgeAccessBatches(ctx, gateway, options.DestinationProject, contributions)
	if err != nil {
		return receipt, err
	}
	receipt.CountsImported = true
	return receipt, nil
}

func importKnowledgeAccessBatches(ctx context.Context, gateway KnowledgeAccessGateway, project string, contributions []KnowledgeAccessContribution) (int, error) {
	completed := 0
	for start := 0; start < len(contributions); start += KnowledgeAccessLimit {
		end := min(start+KnowledgeAccessLimit, len(contributions))
		request := KnowledgeAccessRequest{Imports: contributions[start:end]}
		if _, err := gateway.KnowledgeAccess(ctx, project, request); err != nil {
			return completed, err
		}
		completed += end - start
	}
	return completed, nil
}
