package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"
)

// Pattern is an offline pattern file. Categories are retained locally; this
// representation makes no claim about the gateway's remote schema.
type Pattern struct {
	Title      string   `json:"title"`
	Slug       *string  `json:"slug"`
	Summary    *string  `json:"summary"`
	Body       string   `json:"body"`
	Labels     []string `json:"labels"`
	Categories []string `json:"categories"`
	Version    *string  `json:"version"`
	State      *string  `json:"state"`
	Author     *string  `json:"author"`
}

type PatternOverrides struct {
	Title, Slug, Summary, Author *string
	Labels, Categories           []string
	Version, State               string
}

type patternInput struct {
	Title      *string  `json:"title"`
	Slug       *string  `json:"slug"`
	Summary    *string  `json:"summary"`
	Body       *string  `json:"body"`
	Labels     []string `json:"labels"`
	Categories []string `json:"categories"`
	Version    *string  `json:"version"`
	State      *string  `json:"state"`
	Author     *string  `json:"author"`
}

// LoadPatterns reads and validates one checkout-backed pattern file.
func LoadPatterns(ctx context.Context, directory, file string, overrides PatternOverrides) ([]Pattern, error) {
	text, err := readUTF8File(ctx, directory, file)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", file, err)
	}
	var patterns []Pattern
	switch ext := strings.ToLower(filepath.Ext(file)); ext {
	case ".md", ".markdown":
		patterns = parsePatternMarkdown(text)
	case ".json", ".yaml", ".yml", "":
		var raw any
		if ext == ".json" {
			err = json.Unmarshal([]byte(text), &raw)
		} else {
			err = yaml.Unmarshal([]byte(text), &raw)
		}
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", file, err)
		}
		if catalog, ok := raw.(map[string]any); ok {
			if v, exists := catalog["patterns"]; exists {
				raw = v
			} else {
				raw = []any{raw}
			}
		}
		entries, ok := raw.([]any)
		if !ok {
			return nil, fmt.Errorf("decode %s: expected pattern or array", file)
		}
		for _, entry := range entries {
			if fields, ok := entry.(map[string]any); ok {
				for _, key := range []string{"labels", "categories"} {
					if value, exists := fields[key]; exists && value == nil {
						return nil, fmt.Errorf("decode %s: %s must be an array", file, key)
					}
				}
			}
			encoded, e := json.Marshal(entry)
			if e != nil {
				return nil, fmt.Errorf("decode %s: %w", file, e)
			}
			var in patternInput
			if e = json.Unmarshal(encoded, &in); e != nil {
				return nil, fmt.Errorf("decode %s: %w", file, e)
			}
			if in.Title == nil || in.Body == nil {
				return nil, fmt.Errorf("decode %s: missing title or body", file)
			}
			if in.Labels == nil {
				in.Labels = []string{}
			}
			if in.Categories == nil {
				in.Categories = []string{}
			}
			patterns = append(patterns, Pattern{*in.Title, in.Slug, in.Summary, *in.Body, in.Labels, in.Categories, in.Version, in.State, in.Author})
		}
	default:
		return nil, fmt.Errorf("unsupported pattern file extension %s; use MD, JSON, YAML, or YML", ext)
	}
	if (overrides.Title != nil || overrides.Slug != nil || overrides.Summary != nil) && len(patterns) != 1 {
		return nil, fmt.Errorf("--title, --slug, and --summary can only override single-pattern files")
	}
	slugs := map[string]bool{}
	for i := range patterns {
		p := &patterns[i]
		if overrides.Title != nil {
			p.Title = *overrides.Title
		}
		if overrides.Slug != nil {
			p.Slug = overrides.Slug
		}
		if overrides.Summary != nil {
			p.Summary = overrides.Summary
		}
		if len(overrides.Labels) > 0 {
			p.Labels = overrides.Labels
		}
		if len(overrides.Categories) > 0 {
			p.Categories = overrides.Categories
		}
		if p.Version == nil {
			v := overrides.Version
			if v == "" {
				v = "latest"
			}
			p.Version = &v
		}
		if p.State == nil {
			v := overrides.State
			if v == "" {
				v = "active"
			}
			p.State = &v
		}
		if p.Author == nil {
			p.Author = overrides.Author
		}
		for _, field := range []struct{ name, value string }{{"title", p.Title}, {"body", p.Body}} {
			if strings.TrimSpace(field.value) == "" {
				return nil, fmt.Errorf("patterns[%d].%s must not be empty", i+1, field.name)
			}
		}
		if p.Slug != nil {
			if strings.TrimSpace(*p.Slug) == "" {
				return nil, fmt.Errorf("patterns[%d].slug must not be empty", i+1)
			}
			if slugs[*p.Slug] {
				return nil, fmt.Errorf("duplicate pattern slug %s", *p.Slug)
			}
			slugs[*p.Slug] = true
		}
		for _, field := range []struct{ name, value string }{{"version", *p.Version}, {"state", *p.State}} {
			if strings.TrimSpace(field.value) == "" {
				return nil, fmt.Errorf("patterns[%d].%s must not be empty", i+1, field.name)
			}
		}
	}
	if len(patterns) == 0 {
		return nil, fmt.Errorf("pattern file does not contain any publishable patterns")
	}
	return patterns, nil
}

// PreviewPatterns renders the offline publish representation.
func PreviewPatterns(patterns []Pattern) (string, error) {
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(patterns); err != nil {
		return "", err
	}
	return out.String(), nil
}

// Markdown section and marker conventions follow agent-tools v2.0.0,
// distributed under the Apache License, Version 2.0.
func parsePatternMarkdown(text string) []Pattern {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	starts := []int{}
	var fence byte
	for i, line := range lines {
		t := strings.TrimLeftFunc(line, unicode.IsSpace)
		if len(t) >= 3 && (t[0] == '`' || t[0] == '~') && strings.HasPrefix(t, strings.Repeat(t[:1], 3)) {
			if fence == 0 {
				fence = t[0]
			} else if fence == t[0] {
				fence = 0
			}
			continue
		}
		if fence == 0 && patternHeading(t) == 2 {
			starts = append(starts, i)
		}
	}
	starts = append(starts, len(lines))
	var patterns []Pattern
	for i := 0; i+1 < len(starts); i++ {
		section := lines[starts[i]:starts[i+1]]
		var slug string
		var summary []string
		scope := false
		scopeDone := false
		for _, line := range section {
			t := strings.TrimSpace(line)
			if strings.HasPrefix(t, "<!-- pattern-slug:") && strings.HasSuffix(t, "-->") && slug == "" {
				s := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(t, "<!-- pattern-slug:"), "-->"))
				if !strings.EqualFold(s, "none") {
					slug = s
				}
			}
			if !scopeDone && patternHeading(t) == 3 {
				if scope {
					scope = false
					scopeDone = true
					continue
				}
				scope = strings.EqualFold(strings.TrimSpace(t[4:]), "Scope")
				continue
			}
			if scope {
				if t == "" {
					if len(summary) > 0 {
						scope = false
						scopeDone = true
					}
				} else {
					summary = append(summary, t)
				}
			}
		}
		if slug == "" {
			continue
		}
		labels := []string{}
		cats := []string{"general"}
		for _, p := range []struct{ prefix, label, category string }{{"go-", "go", "programming-language/golang"}, {"ndesign-", "ndesign", "frontend/ndesign"}, {"fullstack-", "fullstack", "application-architecture/fullstack"}} {
			if strings.HasPrefix(slug, p.prefix) {
				labels = []string{p.label}
				cats = []string{p.category}
				break
			}
		}
		var s *string
		if len(summary) > 0 {
			v := strings.Join(summary, " ")
			s = &v
		}
		version, state := "latest", "active"
		patterns = append(patterns, Pattern{strings.TrimSpace(strings.TrimLeftFunc(section[0], unicode.IsSpace)[3:]), &slug, s, strings.TrimRightFunc(strings.Join(section, "\n"), unicode.IsSpace) + "\n", labels, cats, &version, &state, nil})
	}
	return patterns
}
func patternHeading(s string) int {
	n := 0
	for n < len(s) && s[n] == '#' {
		n++
	}
	if n > 0 && n <= 6 && n < len(s) && s[n] == ' ' {
		return n
	}
	return 0
}
