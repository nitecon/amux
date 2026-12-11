package memory

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
)

// ScopedLookupTransport reads current records and performs counted reads.
type ScopedLookupTransport interface {
	RecordTransport
	GetMemory(context.Context, string, string) (storage.GatewayMemory, error)
}

// LookupTransport also discovers authorized scopes for cross-project lookup.
type LookupTransport interface {
	ScopedLookupTransport
	MemoryProjects(context.Context) (*ProjectsResponse, error)
}

type LookupResult struct {
	Input  string                 `json:"input"`
	Memory *storage.GatewayMemory `json:"memory,omitempty"`
	Error  string                 `json:"error,omitempty"`
}

const lookupMissing = "memory ID was not found"

// ResolveCurrentIDs preserves input order and reports missing and ambiguous
// prefixes per item. It accepts 1–100 IDs, uses pull pages only, and never
// increments access counts. Pages reconcile current records rather than
// forming a globally atomic snapshot.
func ResolveCurrentIDs(ctx context.Context, gateway LookupTransport, ids []string) ([]LookupResult, error) {
	if len(ids) == 0 || len(ids) > 100 {
		return nil, fmt.Errorf("provide between 1 and 100 memory IDs")
	}
	projects, err := gateway.MemoryProjects(ctx)
	if err != nil {
		return nil, err
	}
	if projects == nil {
		return nil, fmt.Errorf("gateway returned no memory project inventory")
	}
	scopes := make(map[string]bool)
	for _, p := range projects.Projects {
		// The count leaves out superseded imports, which lookup still resolves.
		if p.ProjectIdent != "" {
			scopes[p.ProjectIdent] = true
		}
	}
	var all []storage.GatewayMemory
	for _, scope := range sortedMemoryScopes(scopes) {
		records, err := CurrentRecords(ctx, gateway, scope)
		if err != nil {
			return nil, err
		}
		for _, record := range records {
			if record.ProjectIdent != scope {
				return nil, fmt.Errorf("gateway returned a memory for a different project")
			}
		}
		all = append(all, records...)
	}
	return matchCurrentIDs(all, ids), nil
}

func matchCurrentIDs(all []storage.GatewayMemory, ids []string) []LookupResult {
	results := make([]LookupResult, len(ids))
	for i, input := range ids {
		results[i].Input = input
		prefix := strings.ToLower(strings.TrimSpace(input))
		if len(prefix) < 4 {
			results[i].Error = "memory ID prefix must contain at least 4 characters"
			continue
		}
		matches := make([]storage.GatewayMemory, 0, 1)
		var exact []storage.GatewayMemory
		for _, record := range all {
			if strings.HasPrefix(record.ID, prefix) {
				matches = append(matches, record)
				if record.ID == prefix {
					exact = append(exact, record)
				}
			}
		}
		if len(exact) > 0 {
			matches = exact
		}
		switch len(matches) {
		case 0:
			results[i].Error = lookupMissing
		case 1:
			value := matches[0]
			results[i].Memory = &value
		default:
			results[i].Error = "memory ID prefix is ambiguous"
		}
	}
	return results
}

func sortedMemoryScopes(scopes map[string]bool) []string {
	keys := make([]string, 0, len(scopes))
	for scope := range scopes {
		keys = append(keys, scope)
	}
	sort.Strings(keys)
	return keys
}

// GetCurrentIDs reads each resolved record once, even when aliases repeat.
func GetCurrentIDs(ctx context.Context, gateway LookupTransport, ids []string) ([]LookupResult, error) {
	results, err := ResolveCurrentIDs(ctx, gateway, ids)
	if err != nil {
		return nil, err
	}
	results, _, err = fetchCurrentIDs(ctx, gateway, results)
	return results, err
}

// GetScopedCurrentIDs resolves 1–100 IDs only inside the explicit project or
// global scope. Duplicate aliases share a counted read; per-item lookup misses
// remain in order. Read transport failures accompany the partial results.
func GetScopedCurrentIDs(ctx context.Context, gateway ScopedLookupTransport, project string, ids []string) ([]LookupResult, error) {
	results, err := resolveScopedCurrentIDs(ctx, gateway, project, ids)
	if err != nil {
		return nil, err
	}
	results, readErr, err := fetchCurrentIDs(ctx, gateway, results)
	if err != nil {
		return nil, err
	}
	return results, readErr
}

// ResolveScopedCurrentID resolves a mutation target without recording an access.
// Full canonical IDs pass through to the existing mutation's revision checks.
func ResolveScopedCurrentID(ctx context.Context, gateway RecordTransport, project, id string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if ValidateRecordID(id) == nil {
		return id, nil
	}
	results, err := resolveScopedCurrentIDs(ctx, gateway, project, []string{id})
	if err != nil {
		return "", err
	}
	if results[0].Error != "" {
		return "", errors.New(results[0].Error)
	}
	return results[0].Memory.ID, nil
}

func resolveScopedCurrentIDs(ctx context.Context, gateway RecordTransport, project string, ids []string) ([]LookupResult, error) {
	if err := ValidateScopedLookupIDs(ids); err != nil {
		return nil, err
	}
	project = projectid.NormalizeIdent(project)
	records, err := CurrentRecords(ctx, gateway, project)
	if err != nil {
		return nil, err
	}
	for _, record := range records {
		if record.ProjectIdent != project {
			return nil, fmt.Errorf("gateway returned a memory for a different project")
		}
	}
	return matchCurrentIDs(records, ids), nil
}

// ValidateScopedLookupIDs checks a batch before any gateway request.
func ValidateScopedLookupIDs(ids []string) error {
	if len(ids) == 0 || len(ids) > 100 {
		return fmt.Errorf("provide between 1 and 100 memory IDs")
	}
	for _, id := range ids {
		if len(strings.TrimSpace(id)) < 4 {
			return fmt.Errorf("memory ID prefix must contain at least 4 characters")
		}
	}
	return nil
}

func fetchCurrentIDs(ctx context.Context, gateway ScopedLookupTransport, results []LookupResult) ([]LookupResult, error, error) {
	type fetched struct {
		record storage.GatewayMemory
		err    error
	}
	cache := make(map[string]fetched)
	var readErr error
	for i := range results {
		item := &results[i]
		if item.Memory == nil {
			continue
		}
		key := item.Memory.ProjectIdent + "\x00" + item.Memory.ID
		value, ok := cache[key]
		if !ok {
			value.record, value.err = gateway.GetMemory(ctx, item.Memory.ProjectIdent, item.Memory.ID)
			if value.err == nil && (value.record.ID != item.Memory.ID || value.record.ProjectIdent != item.Memory.ProjectIdent) {
				value.err = fmt.Errorf("gateway returned a different memory record")
			}
			cache[key] = value
		}
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		if value.err != nil {
			if !ok {
				readErr = errors.Join(readErr, value.err)
			}
			item.Memory = nil
			item.Error = value.err.Error()
			continue
		}
		copy := value.record
		item.Memory = &copy
	}
	return results, readErr, nil
}

// GetPreferredCurrentIDs resolves IDs in the selected scope first, then looks
// for the ones missing there in every other scope the caller may read. The
// selected scope still decides a prefix that matches records in several scopes.
func GetPreferredCurrentIDs(ctx context.Context, gateway LookupTransport, project string, ids []string) ([]LookupResult, error) {
	results, readErr := GetScopedCurrentIDs(ctx, gateway, project, ids)
	if results == nil {
		return nil, readErr
	}
	var missing []string
	for _, result := range results {
		if result.Error == lookupMissing {
			missing = append(missing, result.Input)
		}
	}
	if len(missing) == 0 {
		return results, readErr
	}
	found, err := GetCurrentIDs(ctx, gateway, missing)
	if err != nil {
		return results, errors.Join(readErr, err)
	}
	next := 0
	for i := range results {
		if results[i].Error == lookupMissing {
			results[i] = found[next]
			next++
		}
	}
	return results, readErr
}
