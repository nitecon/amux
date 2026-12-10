package tools

import (
	"strings"

	"github.com/nitecon/amux/storage"
)

// PatternLabels encodes categories using the pinned category: label markers.
// An empty result is omitted on updates, matching the pinned command.
func PatternLabels(labels, categories []string) []string {
	out := []string{}
	seen := map[string]bool{}
	add := func(s string) {
		if strings.TrimSpace(s) != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	for _, s := range labels {
		if !strings.HasPrefix(s, "category:") {
			add(s)
		}
	}
	for _, s := range categories {
		add("category:" + s)
	}
	return out
}

// PatternMetadata separates visible labels from pinned category markers.
func PatternMetadata(labels []string) ([]string, []string) {
	visible := []string{}
	categories := []string{}
	seen := map[string]bool{}
	for _, s := range labels {
		if !strings.HasPrefix(s, "category:") {
			visible = append(visible, s)
			continue
		}
		v := strings.TrimPrefix(s, "category:")
		if strings.TrimSpace(v) != "" && !seen[v] {
			seen[v] = true
			categories = append(categories, v)
		}
	}
	return visible, categories
}

type RemotePattern struct {
	storage.Pattern
	Labels     []string `json:"labels"`
	Categories []string `json:"categories"`
}
type RemotePatternSummary struct {
	storage.PatternSummary
	Labels     []string `json:"labels"`
	Categories []string `json:"categories"`
}

func ProjectPattern(p storage.Pattern) RemotePattern {
	labels, categories := PatternMetadata(p.Labels)
	return RemotePattern{Pattern: p, Labels: labels, Categories: categories}
}
func ProjectPatternSummaries(items []storage.PatternSummary, category *string) []RemotePatternSummary {
	out := []RemotePatternSummary{}
	for _, p := range items {
		labels, categories := PatternMetadata(p.Labels)
		if category != nil {
			found := false
			for _, v := range categories {
				if v == *category {
					found = true
					break
				}
			}
			if !found {
				continue
			}
		}
		out = append(out, RemotePatternSummary{PatternSummary: p, Labels: labels, Categories: categories})
	}
	return out
}
