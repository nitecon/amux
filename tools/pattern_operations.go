package tools

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/nitecon/amux/storage"
)

type PatternGateway interface {
	Get(context.Context, string) (*storage.Pattern, error)
	Create(context.Context, Pattern) (*storage.Pattern, error)
	Update(context.Context, string, Pattern) (*storage.Pattern, error)
}

type PatternPublishItem struct {
	Action  string        `json:"action"`
	Pattern RemotePattern `json:"pattern"`
}
type PatternPublishResult struct {
	Items   []PatternPublishItem `json:"items"`
	Created int                  `json:"created"`
	Updated int                  `json:"updated"`
}

// PublishPatterns validates the complete source before issuing sequential writes.
// Returned results retain confirmed earlier operations if a later call fails.
func PublishPatterns(ctx context.Context, c PatternGateway, directory, file string, overrides PatternOverrides) (PatternPublishResult, error) {
	result := PatternPublishResult{Items: []PatternPublishItem{}}
	patterns, err := LoadPatterns(ctx, directory, file, overrides)
	if err != nil {
		return result, err
	}
	for _, p := range patterns {
		var existing *storage.Pattern
		if p.Slug != nil {
			existing, err = c.Get(ctx, *p.Slug)
			if err != nil {
				return result, fmt.Errorf("find pattern %q: %w", *p.Slug, err)
			}
		}
		var saved *storage.Pattern
		action := "created"
		if existing != nil {
			action = "updated"
			saved, err = c.Update(ctx, existing.ID, p)
		} else {
			saved, err = c.Create(ctx, p)
		}
		if err != nil {
			return result, fmt.Errorf("%s pattern %q: %w", action, p.Title, err)
		}
		if action == "created" {
			result.Created++
		} else {
			result.Updated++
		}
		result.Items = append(result.Items, PatternPublishItem{Action: action, Pattern: ProjectPattern(*saved)})
	}
	return result, nil
}

type PatternUsage struct {
	ID    string   `json:"id"`
	Paths []string `json:"paths"`
}
type PatternCheck struct {
	Usage       PatternUsage  `json:"usage"`
	Pattern     RemotePattern `json:"pattern"`
	Status      string        `json:"status"`
	Replacement *string       `json:"replacement,omitempty"`
}

// PatternUsages parses the pinned .patterns syntax and merges repeated entries.
func PatternUsages(text string) ([]PatternUsage, error) {
	usages := []PatternUsage{}
	current := ""
	for i, line := range strings.Split(text, "\n") {
		line = strings.TrimSuffix(line, "\r")
		trim := strings.TrimSpace(line)
		if trim == "" {
			current = ""
			continue
		}
		if strings.HasPrefix(trim, "#") {
			return nil, fmt.Errorf(".patterns comments are not supported (line %d)", i+1)
		}
		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			if current == "" {
				return nil, fmt.Errorf(".patterns path entry without a pattern id on line %d", i+1)
			}
			if !strings.HasPrefix(trim, "- ") {
				return nil, fmt.Errorf(".patterns path entries must use `  - path` syntax")
			}
			path := strings.TrimSpace(strings.TrimPrefix(trim, "- "))
			if err := patternToken(path, i+1, "path"); err != nil {
				return nil, err
			}
			upsertPatternUsage(&usages, current, []string{path})
			continue
		}
		id, rest, has := strings.Cut(trim, ":")
		id = strings.TrimSpace(id)
		if err := patternToken(id, i+1, "pattern id"); err != nil {
			return nil, err
		}
		paths := []string{}
		if has {
			for _, path := range strings.Split(rest, ",") {
				path = strings.TrimSpace(path)
				if path != "" {
					paths = append(paths, path)
				}
			}
		}
		upsertPatternUsage(&usages, id, paths)
		current = ""
		if strings.HasSuffix(trim, ":") {
			current = id
		}
	}
	return usages, nil
}
func patternToken(s string, line int, label string) error {
	if s == "" {
		return fmt.Errorf(".patterns empty %s on line %d", label, line)
	}
	if strings.HasPrefix(s, "#") {
		return fmt.Errorf(".patterns comments are not supported (line %d)", line)
	}
	return nil
}
func upsertPatternUsage(usages *[]PatternUsage, id string, paths []string) {
	index := -1
	for i := range *usages {
		if (*usages)[i].ID == id {
			index = i
			break
		}
	}
	if index < 0 {
		*usages = append(*usages, PatternUsage{ID: id, Paths: []string{}})
		index = len(*usages) - 1
	}
	p := &(*usages)[index]
	for _, path := range paths {
		if path == "" {
			continue
		}
		found := false
		for _, existing := range p.Paths {
			if existing == path {
				found = true
				break
			}
		}
		if !found {
			p.Paths = append(p.Paths, path)
		}
	}
}
func readPatternUsages(ctx context.Context, directory string) ([]PatternUsage, bool, error) {
	text, err := readUTF8File(ctx, directory, ".patterns")
	if os.IsNotExist(err) {
		return []PatternUsage{}, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	items, err := PatternUsages(text)
	return items, true, err
}

// CheckPatterns reads local usages and resolves each against the gateway.
func CheckPatterns(ctx context.Context, c PatternGateway, directory string) ([]PatternCheck, error) {
	items, _, err := readPatternUsages(ctx, directory)
	if err != nil {
		return nil, err
	}
	checks := make([]PatternCheck, 0, len(items))
	for _, u := range items {
		p, err := c.Get(ctx, u.ID)
		if err != nil {
			return nil, fmt.Errorf("fetch pattern %q: %w", u.ID, err)
		}
		if p == nil {
			checks = append(checks, PatternCheck{Usage: u, Status: "missing"})
			continue
		}
		status := "review"
		var replacement *string
		if p.SupersededBy != nil {
			status = "superseded"
			replacement = p.SupersededBy
		} else if p.Version == "superseded" || p.State == "superseded" {
			status = "superseded"
			s := "(replacement not specified)"
			replacement = &s
		} else if p.State == "active" || p.Version == "latest" {
			status = "active"
		}
		checks = append(checks, PatternCheck{Usage: u, Pattern: ProjectPattern(*p), Status: status, Replacement: replacement})
	}
	return checks, nil
}

// UsePattern records the gateway's canonical ID in the selected checkout.
func UsePattern(ctx context.Context, c PatternGateway, directory, id string, paths []string) (PatternUsage, error) {
	p, err := c.Get(ctx, id)
	if err != nil {
		return PatternUsage{}, err
	}
	if p == nil {
		return PatternUsage{}, fmt.Errorf("pattern %q not found", id)
	}
	items, _, err := readPatternUsages(ctx, directory)
	if err != nil {
		return PatternUsage{}, err
	}
	normalized := make([]string, 0, len(paths))
	for _, path := range paths {
		normalized = append(normalized, strings.ReplaceAll(path, `\`, "/"))
	}
	upsertPatternUsage(&items, p.ID, normalized)
	var out strings.Builder
	var recorded PatternUsage
	for _, item := range items {
		if item.ID == p.ID {
			recorded = item
		}
		if len(item.Paths) == 0 {
			fmt.Fprintf(&out, "%s\n", item.ID)
		} else {
			fmt.Fprintf(&out, "%s:\n", item.ID)
			for _, path := range item.Paths {
				fmt.Fprintf(&out, "  - %s\n", path)
			}
		}
	}
	if err = ctx.Err(); err != nil {
		return PatternUsage{}, err
	}
	parsed, err := PatternUsages(out.String())
	if err != nil {
		return PatternUsage{}, err
	}
	if !slices.EqualFunc(items, parsed, func(a, b PatternUsage) bool {
		return a.ID == b.ID && slices.Equal(a.Paths, b.Paths)
	}) {
		return PatternUsage{}, fmt.Errorf("pattern association cannot be represented in .patterns")
	}
	path, err := checkoutPath(directory, ".patterns")
	if err != nil {
		return PatternUsage{}, err
	}
	if err = os.WriteFile(path, []byte(out.String()), 0666); err != nil {
		return PatternUsage{}, err
	}
	return recorded, nil
}
