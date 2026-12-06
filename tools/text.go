// Portable text operations are adapted from agent-tools v2.0.0 (Apache-2.0).
package tools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// TextTargets controls filesystem operands and output pagination.
type TextTargets struct {
	Paths, Include, Exclude []string
	Limit, Skip             int
}
type GrepOptions struct {
	TextTargets
	Input                                                                          io.Reader
	Fixed, IgnoreCase, Count, FilesWithMatches, FilesWithoutMatch, PathsOnly, Null bool
	Before, After                                                                  int
}
type SedOptions struct {
	TextTargets
	Fixed, IgnoreCase, Global, Write bool
	Line                             string
}

// TextPayload reads an entire UTF-8 pattern or replacement file relative to
// the selected checkout. Absolute paths follow the same policy as text inputs.
func TextPayload(ctx context.Context, directory, path string) (string, error) {
	return readUTF8File(ctx, directory, path)
}

// SedRead returns selected lines from explicit files without modifying them.
func SedRead(ctx context.Context, directory string, paths []string, lines string) (TextResult, error) {
	if len(paths) == 0 {
		return TextResult{}, fmt.Errorf("error: unsupported: we do not have this implemented; you may use similar functionality with `agent-tools read <path> --lines %s` for line ranges or `agent-tools grep <pattern> <path>` for matching lines", lines)
	}
	if lines == "" {
		return TextResult{}, fmt.Errorf("error: invalid-input: missing line range")
	}
	var out strings.Builder
	for _, path := range paths {
		text, err := Read(ctx, directory, path, lines)
		if err != nil {
			return TextResult{}, fmt.Errorf("error: invalid-path: %w", err)
		}
		out.WriteString(text)
	}
	return TextResult{Output: out.String()}, nil
}

// SedPrint implements the read-only -n Np, N,Mp and N,$p forms.
func SedPrint(ctx context.Context, directory string, paths []string, script string) (TextResult, error) {
	body := strings.TrimSpace(script)
	body, ok := strings.CutSuffix(body, "p")
	if ok {
		body = strings.TrimSpace(body)
		start, end, comma := strings.Cut(body, ",")
		start, end = strings.TrimSpace(start), strings.TrimSpace(end)
		valid := func(s string) bool { n, err := strconv.ParseUint(s, 10, strconv.IntSize); return err == nil && n > 0 }
		if valid(start) && (!comma || end == "$" || valid(end)) {
			if comma {
				if end == "$" {
					end = ""
				}
				body = start + ":" + end
			} else {
				body = start
			}
			return SedRead(ctx, directory, paths, body)
		}
	}
	readHint := "`agent-tools read <path> --lines START:END`"
	if len(paths) > 0 {
		readHint = fmt.Sprintf("`agent-tools read %s --lines START:END`", paths[0])
	}
	return TextResult{}, fmt.Errorf("error: unsupported: we do not have this implemented; you may use similar functionality with %s for line ranges or `agent-tools grep <pattern> <path>` for matching lines", readHint)
}

// ParseSedExpression decodes the reference s<delimiter>pattern<delimiter>replacement<delimiter>flags form.
func ParseSedExpression(expression string) (pattern, replacement string, global, ignoreCase bool, err error) {
	runes := []rune(expression)
	if len(runes) == 0 {
		return "", "", false, false, fmt.Errorf("error: invalid-expression: empty expression")
	}
	if runes[0] != 's' {
		return "", "", false, false, fmt.Errorf("error: invalid-expression: only substitution commands are supported (got `%c`)", runes[0])
	}
	if len(runes) < 2 {
		return "", "", false, false, fmt.Errorf("error: invalid-expression: expression missing delimiter")
	}
	delim := runes[1]
	if !validSedDelimiter(delim) {
		return "", "", false, false, fmt.Errorf("error: invalid-expression: delimiter `%c` must be a non-alphanumeric, non-backslash, non-whitespace character", delim)
	}
	var parts []string
	var current strings.Builder
	escaped := false
	for _, r := range runes[2:] {
		if escaped {
			if r != delim {
				current.WriteRune('\\')
			}
			current.WriteRune(r)
			escaped = false
		} else if r == '\\' {
			escaped = true
		} else if r == delim {
			parts = append(parts, current.String())
			current.Reset()
			if len(parts) == 3 {
				break
			}
		} else {
			current.WriteRune(r)
		}
	}
	if escaped {
		current.WriteRune('\\')
	}
	if len(parts) == 2 {
		parts = append(parts, current.String())
	} else if len(parts) < 2 {
		return "", "", false, false, fmt.Errorf("error: invalid-expression: expression must use the form s<delim>pattern<delim>replacement<delim>flags")
	}
	for _, flag := range parts[2] {
		switch flag {
		case 'g':
			if global {
				return "", "", false, false, fmt.Errorf("error: invalid-expression: repeated flag `g`")
			}
			global = true
		case 'i':
			if ignoreCase {
				return "", "", false, false, fmt.Errorf("error: invalid-expression: repeated flag `i`")
			}
			ignoreCase = true
		default:
			return "", "", false, false, fmt.Errorf("error: invalid-expression: unsupported flag `%c`", flag)
		}
	}
	if parts[0] == "" {
		return "", "", false, false, fmt.Errorf("error: invalid-expression: empty pattern")
	}
	return parts[0], parts[1], global, ignoreCase, nil
}

// LooksLikeSedExpression mirrors the reference CLI's expression-vs-path
// classification for sed's read-only line mode. ParseSedExpression remains
// responsible for validating the complete expression.
func LooksLikeSedExpression(expression string) bool {
	runes := []rune(expression)
	return len(runes) >= 2 && runes[0] == 's' && validSedDelimiter(runes[1])
}

func validSedDelimiter(delim rune) bool {
	return !unicode.IsLetter(delim) && !unicode.IsNumber(delim) && !unicode.IsSpace(delim) && delim != '\\'
}

// TextResult retains the reference command's output and exit classification.
type TextResult struct {
	Output   string
	ExitCode int
}

type textFile struct {
	path, absolute, resolved string
	data                     []byte
	info                     os.FileInfo
	skip                     string
	stdin                    bool
	partial                  bool
	diagnosticOnly           bool
}
type textSummary struct{ files, matched, changed, replacements, skipped, warnings, errors int }

func (s textSummary) render(truncated bool) string {
	return fmt.Sprintf("summary: files=%d matched=%d changed=%d replacements=%d skipped=%d warnings=%d errors=%d truncated=%t\n", s.files, s.matched, s.changed, s.replacements, s.skipped, s.warnings, s.errors, truncated)
}

// Grep searches UTF-8 text using supported Rust regex syntax and Unicode
// classes. Unicode word boundaries on non-ASCII input are not yet supported.
func Grep(ctx context.Context, directory, pattern string, options GrepOptions) (TextResult, error) {
	pathModes := 0
	for _, enabled := range []bool{options.FilesWithMatches, options.FilesWithoutMatch, options.PathsOnly} {
		if enabled {
			pathModes++
		}
	}
	if pathModes > 1 {
		return TextResult{}, fmt.Errorf("error: invalid-input: path-family modes are mutually exclusive")
	}
	if options.Count && pathModes > 0 {
		return TextResult{}, fmt.Errorf("error: invalid-input: count and path-family modes are mutually exclusive")
	}
	if options.Null && pathModes == 0 {
		return TextResult{}, fmt.Errorf("error: invalid-input: --null requires --paths-only, --files-with-matches, or --files-without-match")
	}
	if options.Limit <= 0 {
		return TextResult{}, fmt.Errorf("error: invalid-input: --limit must be greater than zero")
	}
	if options.Skip < 0 || options.Before < 0 || options.After < 0 {
		return TextResult{}, fmt.Errorf("error: invalid-input: negative offset or context")
	}
	matcher, asciiBoundary, err := textMatcher(pattern, options.Fixed, options.IgnoreCase)
	if err != nil {
		return TextResult{}, err
	}
	var files []textFile
	for _, path := range options.Paths {
		if path == "-" && len(options.Paths) != 1 {
			return TextResult{}, fmt.Errorf("error: invalid-input: stdin marker cannot be combined with paths")
		}
	}
	if len(options.Paths) == 1 && options.Paths[0] == "-" {
		if options.Input == nil {
			return TextResult{}, fmt.Errorf("error: invalid-input: stdin input is required")
		}
		data, err := io.ReadAll(options.Input)
		if err != nil {
			return TextResult{}, err
		}
		if !utf8.Valid(data) {
			return TextResult{}, fmt.Errorf("error: invalid-input: stdin is not valid UTF-8")
		}
		files = []textFile{{path: "<stdin>", data: data, stdin: true}}
	} else {
		files, err = textFiles(ctx, directory, options.TextTargets)
		if err != nil {
			return TextResult{}, err
		}
	}
	if err := requireASCIIBoundaries(files, asciiBoundary); err != nil {
		return TextResult{}, err
	}
	records := []string{}
	rawPaths := []string{}
	stats := textSummary{}
	success := false
	partial := false
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return TextResult{}, err
		}
		if file.skip != "" {
			if !file.diagnosticOnly {
				stats.skipped++
			}
			stats.warnings++
			partial = partial || file.partial
			records = append(records, file.skip)
			continue
		}
		stats.files++
		lines := textLines(file.data, !file.stdin)
		type hit struct{ line, offset int }
		var hits []hit
		for i, line := range lines {
			for _, index := range matcher.FindAllStringIndex(line, -1) {
				hits = append(hits, hit{i, index[0]})
			}
		}
		matched := len(hits) > 0
		if matched {
			stats.matched++
		}
		success = success || matched
		switch {
		case options.Count:
			records = append(records, fmt.Sprintf("count: %s: %d\n", file.path, len(hits)))
		case options.FilesWithMatches || options.PathsOnly:
			if matched {
				records = append(records, fmt.Sprintf("path-match: %s\n", file.path))
				rawPaths = append(rawPaths, file.path)
			}
		case options.FilesWithoutMatch:
			if !matched {
				records = append(records, fmt.Sprintf("path-no-match: %s\n", file.path))
				rawPaths = append(rawPaths, file.path)
			}
		default:
			lastKind := ""
			lastLine := -1
			for _, h := range hits {
				start := max(0, h.line-options.Before)
				for i := start; i < h.line; i++ {
					if lastKind == "before" && lastLine == i {
						continue
					}
					records = append(records, fmt.Sprintf("context-before: %s:%d: %s\n", file.path, i+1, lines[i]))
					lastKind, lastLine = "before", i
				}
				records = append(records, fmt.Sprintf("match: %s:%d:%d: %s\n", file.path, h.line+1, h.offset+1, lines[h.line]))
				for i := h.line + 1; i < min(len(lines), h.line+options.After+1); i++ {
					if lastKind == "after" && lastLine == i {
						continue
					}
					records = append(records, fmt.Sprintf("context-after: %s:%d: %s\n", file.path, i+1, lines[i]))
					lastKind, lastLine = "after", i
				}
			}
		}
	}
	if options.FilesWithoutMatch {
		success = len(rawPaths) > 0
	}
	if options.Null {
		var output strings.Builder
		for _, p := range rawPaths {
			output.WriteString(p)
			output.WriteByte(0)
		}
		code := 0
		if !success {
			code = 1
		}
		if partial {
			code = 3
		}
		return TextResult{output.String(), code}, nil
	}
	if stats.warnings > 0 {
		statsMatched := stats
		records = append(records, statsMatched.render(options.Skip+options.Limit < len(records)+1))
	}
	output, err := textPaginate(records, options.TextTargets)
	if err != nil {
		return TextResult{}, err
	}
	code := 0
	if !success {
		code = 1
	}
	if partial {
		code = 3
	}
	return TextResult{output, code}, nil
}

// Sed performs a line-oriented substitution. It previews by default; Write
// requests a per-file atomic rewrite after checking the original file identity.
func Sed(ctx context.Context, directory, pattern, replacement string, options SedOptions) (TextResult, error) {
	for _, path := range options.Paths {
		if path == "-" {
			if options.Write {
				return TextResult{}, fmt.Errorf("error: invalid-input: --write cannot target stdin")
			}
			return TextResult{}, fmt.Errorf("error: invalid-input: stdin marker is not accepted in this mode")
		}
	}
	if options.Limit <= 0 {
		return TextResult{}, fmt.Errorf("error: invalid-input: --limit must be greater than zero")
	}
	if options.Skip < 0 {
		return TextResult{}, fmt.Errorf("error: invalid-input: negative offset")
	}
	matcher, asciiBoundary, err := textMatcher(pattern, options.Fixed, options.IgnoreCase)
	if err != nil {
		return TextResult{}, err
	}
	start, end, err := textLineRange(options.Line)
	if err != nil {
		return TextResult{}, err
	}
	if !options.Fixed {
		if err = textValidateReplacement(matcher, replacement); err != nil {
			return TextResult{}, err
		}
	}
	files, err := textFiles(ctx, directory, options.TextTargets)
	if err != nil {
		return TextResult{}, err
	}
	if err := requireASCIIBoundaries(files, asciiBoundary); err != nil {
		return TextResult{}, err
	}
	records := []string{}
	stats := textSummary{}
	partial := false
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return TextResult{}, err
		}
		if file.skip != "" {
			if !file.diagnosticOnly {
				stats.skipped++
			}
			stats.warnings++
			partial = partial || file.partial
			records = append(records, file.skip)
			continue
		}
		stats.files++
		data := file.data
		bom := bytes.HasPrefix(data, []byte{0xef, 0xbb, 0xbf})
		if bom {
			data = data[3:]
		}
		lines := strings.SplitAfter(string(data), "\n")
		var out strings.Builder
		var previews []string
		replacements := 0
		hash := fnv.New64a()
		_, _ = hash.Write([]byte(file.path))
		pathHash := fmt.Sprintf("%016x", hash.Sum64())
		for i, line := range lines {
			if line == "" && i == len(lines)-1 {
				continue
			}
			ending := ""
			if strings.HasSuffix(line, "\r\n") {
				line, ending = strings.TrimSuffix(line, "\r\n"), "\r\n"
			} else if strings.HasSuffix(line, "\n") {
				line, ending = strings.TrimSuffix(line, "\n"), "\n"
			}
			if i+1 < start || (end > 0 && i+1 > end) {
				out.WriteString(line + ending)
				continue
			}
			indexes := matcher.FindAllStringSubmatchIndex(line, -1)
			if !options.Global && len(indexes) > 1 {
				indexes = indexes[:1]
			}
			cursor := 0
			for n, index := range indexes {
				before, after := index[0], index[1]
				out.WriteString(line[cursor:before])
				replacementText := replacement
				if !options.Fixed {
					suffix := line[before:]
					captures := matcher.FindStringSubmatchIndex(suffix)
					replacementText = textExpandCapture(matcher, replacement, suffix, captures)
				}
				out.WriteString(replacementText)
				cursor = after
				replacements++
				previews = append(previews, fmt.Sprintf("preview: r:%s:%d:%d:%d %s:%d:%d %s => %s\n", pathHash, i+1, before+1, n+1, file.path, i+1, before+1, line[before:after], replacementText))
			}
			out.WriteString(line[cursor:] + ending)
		}
		if replacements == 0 {
			continue
		}
		if !options.Write {
			stats.matched++
			stats.changed++
			stats.replacements += replacements
			records = append(records, previews...)
			continue
		}
		rewritten := []byte(out.String())
		if bom {
			rewritten = append([]byte{0xef, 0xbb, 0xbf}, rewritten...)
		}
		if bytes.Equal(rewritten, file.data) {
			stats.warnings++
			records = append(records, fmt.Sprintf("warning: write-unchanged %s: rewritten content is byte-identical to source\n", file.path))
			continue
		}
		if err := textAtomicWrite(file, rewritten); err != nil {
			partial = true
			if errors.Is(err, errTextDrift) {
				stats.warnings++
				records = append(records, fmt.Sprintf("warning: write-drift %s: %s\n", file.path, strings.TrimPrefix(err.Error(), errTextDrift.Error()+": ")))
			} else {
				stats.errors++
				records = append(records, fmt.Sprintf("error: write-failed %s: %s\n", file.path, err))
			}
			continue
		}
		stats.matched++
		stats.changed++
		stats.replacements += replacements
		id := strings.Fields(previews[0])[1]
		records = append(records, fmt.Sprintf("write: %s %s: replacements=%d bytes=%d->%d\n", id, file.path, replacements, len(file.data), len(rewritten)))
	}
	records = append(records, stats.render(options.Skip+options.Limit < len(records)+1))
	output, err := textPaginate(records, options.TextTargets)
	if err != nil {
		return TextResult{}, err
	}
	code := 0
	if partial {
		code = 3
	}
	return TextResult{output, code}, nil
}

func textMatcher(pattern string, fixed, ignoreCase bool) (*regexp.Regexp, bool, error) {
	boundary := false
	if fixed {
		pattern = regexp.QuoteMeta(pattern)
	} else {
		var err error
		pattern, boundary, err = unicodeTextClasses(pattern)
		if err != nil {
			return nil, false, err
		}
	}
	if ignoreCase {
		pattern = "(?i:" + pattern + ")"
	}
	compiled, err := regexp.Compile(pattern)
	if err != nil {
		return nil, false, fmt.Errorf("error: invalid-expression: %w", err)
	}
	return compiled, boundary, nil
}

// Rust's Perl classes use Unicode; Go's shorthand classes are ASCII. Expand
// the supported classes to explicit Unicode ranges before Go compiles them.
func unicodeTextClasses(pattern string) (string, bool, error) {
	var word string
	space := `\x{9}-\x{d}\x{20}\x{85}\x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}`
	var out strings.Builder
	inside := false
	boundary := false
	for i := 0; i < len(pattern); i++ {
		c := pattern[i]
		if c != '\\' || i+1 >= len(pattern) {
			if inside && c == '[' && i+1 < len(pattern) && pattern[i+1] == ':' {
				if end := strings.Index(pattern[i+2:], ":]"); end >= 0 {
					end += i + 4
					out.WriteString(pattern[i:end])
					i = end - 1
					continue
				}
			}
			if inside && c == '[' && i+1 < len(pattern) && pattern[i+1] != ':' {
				return "", false, fmt.Errorf("error: unsupported: nested regex character class")
			}
			// Rust regex treats these as character-class set operators. Go
			// treats the same bytes as literals, which would silently change
			// matches and, for sed, could rewrite the wrong text.
			if inside && i+1 < len(pattern) && (c == '&' || c == '-' || c == '~') && pattern[i+1] == c {
				return "", false, fmt.Errorf("error: unsupported: regex character-class set operator %q", pattern[i:i+2])
			}
			if c == '[' {
				inside = true
			}
			if c == ']' {
				inside = false
			}
			out.WriteByte(c)
			continue
		}
		i++
		c = pattern[i]
		if c == 'Q' {
			// Go accepts \Q...\E, but the pinned Rust regex parser does not.
			return "", false, fmt.Errorf("error: invalid-expression: unrecognized escape sequence \\Q")
		}
		var class string
		negated := false
		switch c {
		case 'w', 'W':
			if word == "" {
				word = `\p{L}\p{Nl}\p{M}\p{Nd}\p{Pc}\x{200c}\x{200d}` + textUnicodeRanges(unicode.Other_Alphabetic)
			}
			class, negated = word, c == 'W'
		case 'd', 'D':
			class, negated = `\p{Nd}`, c == 'D'
		case 's', 'S':
			class, negated = space, c == 'S'
		case 'b', 'B':
			if inside {
				return "", false, fmt.Errorf("error: unsupported: regex boundary inside a character class")
			}
			boundary = true
			out.WriteByte('\\')
			out.WriteByte(c)
			continue
		default:
			out.WriteByte('\\')
			out.WriteByte(c)
			continue
		}
		if inside && c == 'D' {
			out.WriteString(`\P{Nd}`)
			continue
		}
		if inside && negated {
			return "", false, fmt.Errorf("error: unsupported: complemented Unicode regex class \\%c inside a character class", c)
		}
		if inside {
			out.WriteString(class)
			continue
		}
		out.WriteByte('[')
		if negated {
			out.WriteByte('^')
		}
		out.WriteString(class)
		out.WriteByte(']')
	}
	return out.String(), boundary, nil
}

func requireASCIIBoundaries(files []textFile, required bool) error {
	if !required {
		return nil
	}
	for _, file := range files {
		if file.skip != "" {
			continue
		}
		data := file.data
		if !file.stdin {
			data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
		}
		for _, b := range data {
			if b >= utf8.RuneSelf {
				return fmt.Errorf("error: unsupported: Unicode word boundaries in non-ASCII text")
			}
		}
	}
	return nil
}

func textUnicodeRanges(table *unicode.RangeTable) string {
	var out strings.Builder
	emit := func(first, last, stride uint32) {
		if stride == 1 {
			fmt.Fprintf(&out, `\x{%x}-\x{%x}`, first, last)
			return
		}
		for value := first; value <= last; value += stride {
			fmt.Fprintf(&out, `\x{%x}`, value)
		}
	}
	for _, r := range table.R16 {
		emit(uint32(r.Lo), uint32(r.Hi), uint32(r.Stride))
	}
	for _, r := range table.R32 {
		emit(r.Lo, r.Hi, r.Stride)
	}
	return out.String()
}
func textValidateReplacement(matcher *regexp.Regexp, replacement string) error {
	for i := 0; i < len(replacement); i++ {
		if replacement[i] != '$' {
			continue
		}
		i++
		if i >= len(replacement) {
			break
		}
		if replacement[i] == '$' {
			continue
		}
		name := ""
		if replacement[i] == '{' {
			end := strings.IndexByte(replacement[i+1:], '}')
			if end < 0 {
				return fmt.Errorf("error: invalid-expression: unterminated `${...}` capture reference")
			}
			name = replacement[i+1 : i+1+end]
			i += end + 1
		} else if replacement[i] >= '0' && replacement[i] <= '9' {
			start := i
			for i < len(replacement) && replacement[i] >= '0' && replacement[i] <= '9' {
				i++
			}
			name = replacement[start:i]
			i--
		} else {
			continue
		}
		if n, e := strconv.Atoi(name); e == nil {
			if n <= matcher.NumSubexp() {
				continue
			}
		} else if matcher.SubexpIndex(name) >= 0 {
			continue
		}
		return fmt.Errorf("error: invalid-expression: unknown capture `%s`", name)
	}
	return nil
}

// textExpandCapture follows Rust's replacement syntax, including numeric
// capture names with leading zeroes, which Go's regexp expansion treats as names.
func textExpandCapture(matcher *regexp.Regexp, replacement, source string, captures []int) string {
	var out strings.Builder
	for i := 0; i < len(replacement); {
		if replacement[i] != '$' {
			out.WriteByte(replacement[i])
			i++
			continue
		}
		if i+1 < len(replacement) && replacement[i+1] == '$' {
			out.WriteByte('$')
			i += 2
			continue
		}
		start, end := i+1, i+1
		if start < len(replacement) && replacement[start] == '{' {
			start++
			end = strings.IndexByte(replacement[start:], '}')
			if end < 0 {
				out.WriteByte('$')
				i++
				continue
			}
			end += start
			i = end + 1
		} else {
			for end < len(replacement) && (replacement[end] == '_' || replacement[end] >= '0' && replacement[end] <= '9' || replacement[end] >= 'A' && replacement[end] <= 'Z' || replacement[end] >= 'a' && replacement[end] <= 'z') {
				end++
			}
			if start == end {
				out.WriteByte('$')
				i++
				continue
			}
			i = end
		}
		name := replacement[start:end]
		index, err := strconv.Atoi(name)
		if err != nil {
			index = matcher.SubexpIndex(name)
		}
		if index >= 0 && index < len(captures)/2 && captures[index*2] >= 0 {
			out.WriteString(source[captures[index*2]:captures[index*2+1]])
		}
	}
	return out.String()
}
func textLineRange(value string) (int, int, error) {
	if value == "" {
		return 1, 0, nil
	}
	parts := strings.Split(value, ":")
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("error: invalid-input: invalid line range")
	}
	start, end := 1, 0
	var err error
	if parts[0] != "" {
		start, err = strconv.Atoi(parts[0])
		if err != nil || start < 1 {
			return 0, 0, fmt.Errorf("error: invalid-input: invalid line range")
		}
	}
	if parts[1] != "" {
		end, err = strconv.Atoi(parts[1])
		if err != nil || end < start {
			return 0, 0, fmt.Errorf("error: invalid-input: invalid line range")
		}
	}
	return start, end, nil
}
func textLines(data []byte, stripBOM bool) []string {
	if stripBOM {
		data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	}
	if len(data) == 0 {
		return nil
	}
	lines := strings.Split(string(data), "\n")
	if strings.HasSuffix(string(data), "\n") {
		lines = lines[:len(lines)-1]
	}
	for i := range lines {
		if i < len(lines)-1 || bytes.HasSuffix(data, []byte("\n")) {
			lines[i] = strings.TrimSuffix(lines[i], "\r")
		}
	}
	return lines
}
func textPaginate(records []string, options TextTargets) (string, error) {
	if options.Limit <= 0 || options.Skip < 0 {
		return "", fmt.Errorf("error: invalid-input: invalid limit or skip")
	}
	start := min(options.Skip, len(records))
	shown := min(options.Limit, len(records)-start)
	out := strings.Join(records[start:start+shown], "")
	if remain := len(records) - start - shown; remain > 0 {
		out += fmt.Sprintf("truncated: output-limit shown=%d remaining=%d\nresume: --skip %d --limit %d\n", shown, remain, start+shown, options.Limit)
	}
	return out, nil
}

func textFiles(ctx context.Context, directory string, options TextTargets) ([]textFile, error) {
	if options.Limit <= 0 || options.Skip < 0 {
		return nil, fmt.Errorf("error: invalid-input: invalid limit or skip")
	}
	root, err := absoluteCheckoutPath(directory, ".")
	if err != nil {
		return nil, err
	}
	if runtime.GOOS == "windows" {
		// The child's Windows working directory preserves short-name aliases.
		// Keep that spelling for strip-prefix display and preview identifiers;
		// resolveFilesystemPath still checks each actual file's target below.
		root, err = filepath.Abs(root)
	} else {
		root, err = resolveFilesystemPath(root)
	}
	if err != nil {
		return nil, err
	}
	for _, pattern := range append(append([]string{}, options.Include...), options.Exclude...) {
		if pattern == "" {
			return nil, fmt.Errorf("error: invalid-input: empty glob")
		}
	}
	paths := options.Paths
	if len(paths) == 0 {
		paths = []string{"."}
	}
	var result []textFile
	add := func(path, logical string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		absolute, err := checkoutPath(root, path)
		if err != nil {
			return err
		}
		display := logical
		if display == "" {
			display = absolute
		}
		if logical == "" {
			if rel, found := strings.CutPrefix(absolute, strings.TrimRight(root, string(filepath.Separator))+string(filepath.Separator)); found {
				display = rel
				for strings.HasPrefix(display, "."+string(filepath.Separator)) {
					display = display[2:]
				}
			}
		}
		display = filepath.ToSlash(display)
		matched := func(patterns []string) bool {
			for _, pattern := range patterns {
				if textGlob(pattern, display) || textGlob(pattern, filepath.Base(display)) {
					return true
				}
			}
			return false
		}
		if matched(options.Exclude) || len(options.Include) > 0 && !matched(options.Include) {
			result = append(result, textFile{path: display, absolute: absolute, skip: fmt.Sprintf("skip: warning: path-skipped %s: excluded by explicit filter\n", display)})
			return nil
		}
		info, e := os.Stat(absolute)
		if e != nil {
			result = append(result, textFile{path: display, absolute: absolute, skip: fmt.Sprintf("skip: warning: traversal-error %s: %s\n", display, e), partial: true})
			return nil
		}
		// On Windows SameFile loads file identity lazily. Capture it during
		// preflight so a later replacement cannot become the baseline.
		if !os.SameFile(info, info) {
			result = append(result, textFile{path: display, absolute: absolute, skip: fmt.Sprintf("skip: warning: traversal-error %s: cannot capture file identity\n", display), partial: true})
			return nil
		}
		resolved, e := resolveFilesystemPath(absolute)
		if e != nil {
			result = append(result, textFile{path: display, absolute: absolute, skip: fmt.Sprintf("skip: warning: traversal-error %s: %s\n", display, e), partial: true})
			return nil
		}
		data, e := os.ReadFile(absolute)
		if e != nil {
			result = append(result, textFile{path: display, absolute: absolute, skip: fmt.Sprintf("skip: warning: traversal-error %s: %s\n", display, e), partial: true})
			return nil
		}
		label, reason := "", ""
		switch {
		case bytes.IndexByte(data, 0) >= 0:
			label, reason = "binary-skipped", "file contains a NUL byte"
		case bytes.HasPrefix(data, []byte{0xff, 0xfe}) || bytes.HasPrefix(data, []byte{0xfe, 0xff}):
			label, reason = "unsupported-encoding", "file uses an unsupported encoding"
		case !utf8.Valid(bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})):
			label, reason = "invalid-utf8", "file is not valid UTF-8"
		}
		file := textFile{path: display, absolute: absolute, resolved: resolved, data: data, info: info}
		if label != "" {
			file.skip = fmt.Sprintf("skip: warning: %s %s: %s\n", label, display, reason)
		}
		result = append(result, file)
		return nil
	}
	for _, path := range paths {
		if path == "-" {
			return nil, fmt.Errorf("error: unsupported: stdin text input")
		}
		absolute, err := checkoutPath(root, path)
		if err != nil {
			return nil, err
		}
		logical := ""
		if runtime.GOOS == "windows" && filepath.VolumeName(path) != "" && !filepath.IsAbs(path) {
			logical = path
		}
		info, e := os.Stat(absolute)
		if e != nil {
			if logical != "" {
				return nil, fmt.Errorf("error: invalid-path: %s", filepath.ToSlash(logical))
			}
			return nil, fmt.Errorf("error: invalid-path: %s", filepath.ToSlash(filepath.Clean(path)))
		}
		if info.Mode().IsRegular() {
			if err := add(absolute, logical); err != nil {
				return nil, err
			}
			continue
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("error: invalid-path: unsupported file type: %s", path)
		}
		globalIgnore, err := textGlobalIgnore(ctx, absolute)
		if err != nil {
			return nil, err
		}
		walkRoot := absolute
		if logical != "" {
			if resolved, resolveErr := resolveFilesystemPath(absolute); resolveErr == nil {
				walkRoot = resolved
			}
		}
		var traversalErr error
		walkOptions := checkoutWalkOptions{gitWithoutRepo: true, globalIgnore: globalIgnore, onError: func(path string, err error) {
			if logical != "" {
				if relative, relErr := filepath.Rel(walkRoot, path); relErr == nil && filepath.IsLocal(relative) {
					path = logical
					if relative != "." {
						path = driveRelativeDisplayChild(logical, relative)
					}
					if pathErr, ok := err.(*os.PathError); ok {
						err = &os.PathError{Op: pathErr.Op, Path: path, Err: pathErr.Err}
					}
				}
			}
			result = append(result, textFile{path: filepath.ToSlash(path), skip: fmt.Sprintf("warning: traversal-error: %s: %s\n", path, err), partial: true, diagnosticOnly: true})
		}}
		e = walkCheckoutWithOptions(ctx, absolute, -1, walkOptions, func(relative string, entry os.DirEntry) {
			if traversalErr != nil {
				return
			}
			target, err := checkoutPath(absolute, relative)
			if err != nil {
				traversalErr = err
				return
			}
			if entry.IsDir() {
				return
			}
			if entry.Type()&os.ModeSymlink != 0 || !entry.Type().IsRegular() {
				return
			}
			display := ""
			if logical != "" {
				display = driveRelativeDisplayChild(logical, relative)
			}
			traversalErr = add(target, display)
		})
		if e != nil {
			return nil, e
		}
		if traversalErr != nil {
			return nil, traversalErr
		}
	}
	sort.SliceStable(result, func(i, j int) bool {
		if result[i].diagnosticOnly != result[j].diagnosticOnly {
			return !result[i].diagnosticOnly
		}
		return result[i].path < result[j].path
	})
	return result, nil
}

// Preserve the Rust walker's original drive-relative spelling for display and
// preview identities. In particular, C: followed by a name stays C:name.
func driveRelativeDisplayChild(root, relative string) string {
	if len(root) == len(filepath.VolumeName(root)) || strings.HasSuffix(root, `\`) || strings.HasSuffix(root, "/") {
		return root + relative
	}
	return root + `\` + relative
}

func textGlobalIgnore(ctx context.Context, directory string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	home, _ := os.UserHomeDir()
	configDir := os.Getenv("XDG_CONFIG_HOME")
	if configDir == "" {
		configDir = filepath.Join(home, ".config")
	}
	setting := regexp.MustCompile(`(?im)^\s*excludesfile\s*=\s*"?\s*(\S+?)\s*"?\s*$`)
	for _, config := range []string{filepath.Join(home, ".gitconfig"), filepath.Join(configDir, "git", "config")} {
		data, err := os.ReadFile(config)
		if err != nil {
			continue
		}
		match := setting.FindSubmatch(data)
		if len(match) != 2 || !utf8.Valid(match[1]) {
			continue
		}
		path := strings.ReplaceAll(string(match[1]), "~", home)
		if !filepath.IsAbs(path) {
			path = filepath.Join(directory, path)
		}
		return path, nil
	}
	return filepath.Join(configDir, "git", "ignore"), nil
}
func textGlob(pattern, value string) bool {
	p, v := []byte(pattern), []byte(value)
	i, j, star, mark := 0, 0, -1, 0
	for j < len(v) {
		if i < len(p) && (p[i] == '?' || p[i] == v[j]) {
			i++
			j++
		} else if i < len(p) && p[i] == '*' {
			star = i
			i++
			mark = j
		} else if star >= 0 {
			i = star + 1
			mark++
			j = mark
		} else {
			return false
		}
	}
	for i < len(p) && p[i] == '*' {
		i++
	}
	return i == len(p)
}

var errTextDrift = errors.New("file changed since preview")

func textAtomicWrite(file textFile, data []byte) error {
	target, err := resolveFilesystemPath(file.absolute)
	if err != nil {
		return fmt.Errorf("%w: %v", errTextDrift, err)
	}
	if target != file.resolved {
		return fmt.Errorf("%w: file target changed since preview", errTextDrift)
	}
	info, err := os.Stat(file.absolute)
	if err != nil {
		return fmt.Errorf("%w: %v", errTextDrift, err)
	}
	if !os.SameFile(file.info, info) {
		return fmt.Errorf("%w: file identity (dev/inode) changed since preview", errTextDrift)
	}
	old, err := os.ReadFile(file.absolute)
	if err != nil {
		return fmt.Errorf("%w: %v", errTextDrift, err)
	}
	if !bytes.Equal(old, file.data) {
		return fmt.Errorf("%w: file content hash changed since preview", errTextDrift)
	}
	temp, err := os.CreateTemp(filepath.Dir(target), ".amux-sed-*")
	if err != nil {
		return err
	}
	name := temp.Name()
	defer os.Remove(name)
	if _, err = temp.Write(data); err != nil {
		temp.Close()
		return err
	}
	if err = temp.Chmod(info.Mode().Perm()); err != nil {
		temp.Close()
		return err
	}
	if err = temp.Close(); err != nil {
		return err
	}
	again, err := resolveFilesystemPath(file.absolute)
	if err != nil || again != target {
		return fmt.Errorf("%w: file target changed since preview", errTextDrift)
	}
	info, err = os.Stat(file.absolute)
	if err != nil || !os.SameFile(file.info, info) {
		return fmt.Errorf("%w: file identity (dev/inode) changed since preview", errTextDrift)
	}
	old, err = os.ReadFile(file.absolute)
	if err != nil || !bytes.Equal(old, file.data) {
		return fmt.Errorf("%w: file content hash changed since preview", errTextDrift)
	}
	return os.Rename(name, target)
}
