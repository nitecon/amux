package tools

// Relationship resolution is adapted from agent-tools v2.0.0 (Apache-2.0).
// This Go translation resolves only the pinned name/path heuristics; it does
// not perform compiler or language-server resolution.
// Source: https://github.com/nitecon/agent-tools/blob/v2.0.0/crates/agent-knowledge/src/store.rs

import (
	"context"
	"path"
	"strings"
)

type relationshipSnapshot struct {
	Path, Language string
	Symbols        []SymbolRecord
	Relationships  []relationship
}

type resolvedRelationship struct {
	SourcePath, TargetPath, TargetStableKey, TargetKind, Confidence string
	Relationship                                                    relationship
}

type resolutionCandidate struct {
	path, name, kind, stableKey, language string
	score                                 int
}

type resolutionName struct{ language, normalized string }

// resolveRelationships resolves one immutable set of parsed file snapshots.
// Equal best scores remain ambiguous, including exact duplicate names.
func resolveRelationships(ctx context.Context, snapshots []relationshipSnapshot) ([]resolvedRelationship, error) {
	byName := make(map[resolutionName][]resolutionCandidate)
	for _, snapshot := range snapshots {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		keys := stableSymbolKeys(snapshot.Symbols)
		for i, symbol := range snapshot.Symbols {
			candidate := resolutionCandidate{
				path: snapshot.Path, name: symbol.Name, kind: symbol.Kind, stableKey: keys[i], language: snapshot.Language,
			}
			lookup := resolutionName{language: snapshot.Language, normalized: sqliteLower(symbol.Name)}
			byName[lookup] = append(byName[lookup], candidate)
		}
	}

	var result []resolvedRelationship
	for _, snapshot := range snapshots {
		for _, rel := range snapshot.Relationships {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			resolved := resolvedRelationship{SourcePath: snapshot.Path, Relationship: rel, Confidence: rel.Confidence}
			var candidates []resolutionCandidate
			if rel.Kind == "imports" {
				candidates = importCandidates(snapshot, rel, snapshots, byName)
			} else {
				candidates = symbolCandidates(snapshot, rel, byName)
			}
			if len(candidates) == 0 {
				result = append(result, resolved)
				continue
			}
			bestScore := candidates[0].score
			bestCount := 1
			best := candidates[0]
			for _, candidate := range candidates[1:] {
				if candidate.score > bestScore {
					bestScore, bestCount, best = candidate.score, 1, candidate
				} else if candidate.score == bestScore {
					bestCount++
				}
			}
			if bestCount != 1 {
				resolved.Confidence = "ambiguous"
				result = append(result, resolved)
				continue
			}
			resolved.TargetPath = best.path
			resolved.TargetStableKey = best.stableKey
			resolved.TargetKind = best.kind
			resolved.Confidence = "resolved"
			if snapshot.Language == "C#" && (rel.Kind == "inherits" || rel.Kind == "implements") {
				if best.kind == "interface" {
					resolved.Relationship.Kind = "implements"
				} else {
					resolved.Relationship.Kind = "inherits"
				}
			}
			result = append(result, resolved)
		}
	}
	return result, nil
}

func symbolCandidates(source relationshipSnapshot, rel relationship, symbols map[resolutionName][]resolutionCandidate) []resolutionCandidate {
	qualifier, target := splitResolutionTarget(rel.Target)
	if target == "" {
		return nil
	}
	candidates := symbols[resolutionName{language: source.Language, normalized: sqliteLower(target)}]
	var scored []resolutionCandidate
	for _, candidate := range candidates {
		if rel.Kind != "calls" && isNonResolvableTargetKind(candidate.kind) {
			continue
		}
		if candidate.name == target {
			candidate.score += 20
		}
		if candidate.path == source.Path {
			candidate.score += 100
		}
		if qualifier != "" && pathMatchesQualifier(candidate.path, qualifier) {
			candidate.score += 60
		}
		scored = append(scored, candidate)
	}
	return scored
}

func importCandidates(source relationshipSnapshot, rel relationship, snapshots []relationshipSnapshot, symbols map[resolutionName][]resolutionCandidate) []resolutionCandidate {
	normalized := normalizeImportReference(rel.Target)
	// Rust's Path::join preserves `..` components in this lookup.
	trimmed := normalized
	for strings.HasPrefix(trimmed, "./") {
		trimmed = strings.TrimPrefix(trimmed, "./")
	}
	parent := path.Dir(source.Path)
	relativeTarget := trimmed
	if parent != "." && !strings.HasPrefix(trimmed, "/") {
		relativeTarget = parent + "/" + trimmed
	}
	var candidates []resolutionCandidate
	for _, snapshot := range snapshots {
		candidatePath := snapshot.Path
		if candidatePath == source.Path {
			continue
		}
		withoutExtension := stripKnownExtension(candidatePath)
		score := 0
		switch {
		case candidatePath == normalized || withoutExtension == normalized:
			score = 120
		case candidatePath == relativeTarget || withoutExtension == relativeTarget:
			score = 110
		case strings.HasSuffix(candidatePath, "/"+normalized) || strings.HasSuffix(withoutExtension, "/"+normalized):
			score = 80
		case path.Base(withoutExtension) == path.Base(normalized):
			score = 40
		}
		if score > 0 {
			candidates = append(candidates, resolutionCandidate{path: candidatePath, name: candidatePath, kind: "file", score: score})
		}
	}
	if len(candidates) == 0 && strings.Contains(rel.Target, "::") {
		for _, candidate := range symbolCandidates(source, rel, symbols) {
			candidate.score += 30
			candidates = append(candidates, candidate)
		}
	}
	return candidates
}

func isNonResolvableTargetKind(kind string) bool {
	switch kind {
	case "fn", "method", "var", "prop":
		return true
	default:
		return false
	}
}

func splitResolutionTarget(raw string) (qualifier, target string) {
	raw = strings.Trim(strings.TrimSpace(raw), `"'<>`)
	for _, separator := range []string{"::", "->", "."} {
		if i := strings.LastIndex(raw, separator); i >= 0 {
			return raw[:i], trimResolutionGeneric(raw[i+len(separator):])
		}
	}
	return "", trimResolutionGeneric(raw)
}

func trimResolutionGeneric(target string) string {
	if i := strings.IndexAny(target, "<(["); i >= 0 {
		target = target[:i]
	}
	return strings.TrimSpace(target)
}

func pathMatchesQualifier(file, qualifier string) bool {
	qualifier = trimRustPathPrefix(qualifier)
	qualifier = strings.NewReplacer("::", "/", ".", "/").Replace(qualifier)
	stemmed := stripKnownExtension(file)
	return strings.HasSuffix(stemmed, qualifier) || strings.HasSuffix(qualifier, path.Base(stemmed))
}

func normalizeImportReference(raw string) string {
	normalized := strings.Trim(strings.TrimSpace(raw), `"'<>`)
	normalized = strings.ReplaceAll(trimRustPathPrefix(normalized), "::", "/")
	if strings.HasPrefix(normalized, ".") || resolutionExtension(normalized) != "" {
		return normalized
	}
	return strings.ReplaceAll(normalized, ".", "/")
}

func trimRustPathPrefix(value string) string {
	for _, prefix := range []string{"crate::", "self::", "super::"} {
		if strings.HasPrefix(value, prefix) {
			return strings.TrimPrefix(value, prefix)
		}
	}
	return value
}

func stripKnownExtension(file string) string {
	extension := resolutionExtension(file)
	return strings.TrimSuffix(file, extension)
}

func resolutionExtension(file string) string {
	base := path.Base(file)
	if strings.HasPrefix(base, ".") && !strings.Contains(base[1:], ".") {
		return ""
	}
	return path.Ext(file)
}

func sqliteLower(value string) string {
	bytes := []byte(value)
	for i, b := range bytes {
		if b >= 'A' && b <= 'Z' {
			bytes[i] = b + ('a' - 'A')
		}
	}
	return string(bytes)
}
