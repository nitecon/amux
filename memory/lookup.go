package memory

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/nitecon/amux/storage"
)

// LookupTransport resolves current records without recording reads, then performs
// counted reads only for the records the caller actually requests.
type LookupTransport interface {
	RecordTransport
	MemoryProjects(context.Context) (*ProjectsResponse, error)
	GetMemory(context.Context, string, string) (storage.GatewayMemory, error)
}

type LookupResult struct {
	Input  string                 `json:"input"`
	Memory *storage.GatewayMemory `json:"memory,omitempty"`
	Error  string                 `json:"error,omitempty"`
}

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
		if p.ProjectIdent != "" && p.MemoryCount > 0 {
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
			results[i].Error = "memory ID was not found"
		case 1:
			value := matches[0]
			results[i].Memory = &value
		default:
			results[i].Error = "memory ID prefix is ambiguous"
		}
	}
	return results, nil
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
	type fetched struct {
		record storage.GatewayMemory
		err    error
	}
	cache := make(map[string]fetched)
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
			return nil, err
		}
		if value.err != nil {
			item.Memory = nil
			item.Error = value.err.Error()
			continue
		}
		copy := value.record
		item.Memory = &copy
	}
	return results, nil
}
