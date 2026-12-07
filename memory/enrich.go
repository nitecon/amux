package memory

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

type derivedMemoryContent struct {
	title, description *string
	sources            []string
}

// deriveMemoryContent follows the pinned agent-memory structural enrichment of a
// current body; it does not inspect Git history or external data.
func deriveMemoryContent(body string) derivedMemoryContent {
	scan := body
	if len(scan) > 64*1024 {
		end := 64 * 1024
		for end > 0 && !utf8.RuneStart(scan[end]) {
			end--
		}
		scan = scan[:end]
	}
	var lines []string
	for _, line := range strings.Split(scan, "\n") {
		line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "#>*-+"))
		if line != "" {
			lines = append(lines, strings.Join(strings.Fields(line), " "))
			if len(lines) == 2 {
				break
			}
		}
	}
	result := derivedMemoryContent{}
	if len(lines) > 0 {
		headline := lines[0]
		subject, claim, hasColon := strings.Cut(headline, ":")
		subject = strings.TrimSpace(subject)
		claim = strings.TrimSpace(claim)
		if hasColon && !strings.Contains(subject, ". ") && len([]rune(subject)) >= 8 && len([]rune(subject)) <= 120 && claim != "" {
			result.title = &subject
			value := truncateMemoryDescription(claim, 240)
			result.description = &value
		} else if len([]rune(headline)) <= 120 {
			result.title = &headline
			if len(lines) > 1 {
				value := truncateMemoryDescription(lines[1], 240)
				result.description = &value
			}
		} else {
			value := truncateMemoryDescription(headline, 240)
			result.description = &value
		}
	}
	extensions := map[string]bool{"rs": true, "py": true, "ts": true, "tsx": true, "js": true, "jsx": true, "go": true, "java": true, "rb": true, "c": true, "h": true, "cpp": true, "md": true, "yaml": true, "yml": true, "toml": true, "json": true, "sh": true, "sql": true, "tf": true, "proto": true}
	seen := map[string]bool{}
	for _, token := range strings.Fields(scan) {
		token = strings.Trim(token, "`\"'()[]<>")
		token = strings.TrimRight(token, ".,;:!?")
		citable := strings.HasPrefix(token, "http://") || strings.HasPrefix(token, "https://")
		if !citable && strings.Contains(token, "/") && !strings.Contains(token, "://") && len(token) <= 200 {
			lastDot := strings.LastIndexByte(token, '.')
			lastSlash := strings.LastIndexByte(token, '/')
			citable = lastDot > lastSlash && extensions[token[lastDot+1:]] && lastSlash+1 < len(token) && token[lastSlash+1] != '.'
			if citable {
				for _, r := range token {
					if !unicode.IsLetter(r) && !unicode.IsNumber(r) && !strings.ContainsRune("/._-+@", r) {
						citable = false
						break
					}
				}
			}
		}
		if citable && !seen[token] {
			seen[token] = true
			result.sources = append(result.sources, token)
			if len(result.sources) == 8 {
				break
			}
		}
	}
	return result
}
func truncateMemoryDescription(value string, max int) string {
	r := []rune(value)
	if len(r) <= max {
		return value
	}
	prefix := string(r[:max])
	if i := strings.LastIndexByte(prefix, ' '); i >= 0 && len([]rune(prefix[:i])) >= max/2 {
		prefix = prefix[:i]
	}
	return strings.TrimRightFunc(prefix, func(r rune) bool { return unicode.IsSpace(r) || r == ',' }) + "…"
}
func derivedMemorySourceKey(resource string) string {
	sum := sha256.Sum256([]byte(resource))
	return fmt.Sprintf("auto-%x", sum)[:17]
}
