package tools

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
)

// ObserveKnowledgePaths counts indexed physical files, without building an index.
// Counting is best effort and never affects the caller's result.
func ObserveKnowledgePaths(ctx context.Context, gateway IndexGateway, project, directory string, paths []string) {
	(CheckoutTools{}).ObserveKnowledgePaths(ctx, gateway, project, directory, paths)
}

func (ops CheckoutTools) ObserveKnowledgePaths(ctx context.Context, gateway IndexGateway, project, directory string, paths []string) {
	if gateway == nil || (reflect.ValueOf(gateway).Kind() == reflect.Ptr && reflect.ValueOf(gateway).IsNil()) || project == "" || len(paths) == 0 || knowledgeObservationDisabled() || ctx.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, knowledgeAccessTimeout)
	defer cancel()
	access, ok := gateway.(KnowledgeAccessGateway)
	if !ok {
		return
	}
	local, err := projectid.FromParts(directory, "")
	if err != nil {
		return
	}
	identities := []projectid.Identity{local}
	if repo, err := ops.git().Resolve(ctx, directory); err == nil && repo.ID != local.ID {
		identities = append(identities, repo)
	}
	var index *storage.CodeIndex
	var checkout projectid.Identity
	for _, identity := range identities {
		candidate, err := gateway.CodeIndex(ctx, project, identity.ID)
		if err != nil || candidate == nil || candidate.CheckoutID != identity.ID || ValidateCodeIndex(*candidate, project, identity.Upstream) != nil {
			continue
		}
		validated, err := ops.indexedCheckout(ctx, candidate, directory)
		if err != nil {
			continue
		}
		index = candidate
		checkout = validated
		break
	}
	if index == nil {
		return
	}
	public, err := ops.graphPublicNamespace(ctx, checkout.Directory, index.Repository == "")
	if err != nil {
		return
	}
	files := make(map[string]bool, len(index.Files))
	for _, f := range index.Files {
		files[f.Path] = true
	}
	var uris []string
	for _, path := range paths {
		name, err := absoluteCheckoutPath(directory, path)
		if err != nil {
			continue
		}
		resolved, err := resolveFilesystemPath(name)
		if err != nil || !knowledgeContained(checkout.Directory, resolved) {
			continue
		}
		info, err := os.Stat(resolved)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		rel, err := filepath.Rel(checkout.Directory, resolved)
		if err != nil {
			continue
		}
		rel = filepath.ToSlash(rel)
		if files[rel] && !strings.HasPrefix(rel, "../") {
			uris = append(uris, "repo://"+public+"/"+rel)
		}
	}
	recordKnowledgeAccess(ctx, access, project, uris)
}
