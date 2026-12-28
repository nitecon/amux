// Package tools implements checkout-backed agent tools.
package tools

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	projectid "github.com/nitecon/amux/identity/project"
)

// CheckoutTools runs checkout-backed operations with a repository reader.
// The zero value uses the native Git adapter.
type CheckoutTools struct {
	Git CheckoutGit
	// CheckIgnored rejects writes to ignored paths before a bundle import.
	CheckIgnored func(context.Context, string, []string) error
}

// CheckoutGit observes repository metadata and the staged Git index.
// Filesystem content and parsing remain owned by the checkout tools.
type CheckoutGit interface {
	Resolve(context.Context, string) (projectid.Identity, error)
	Observe(context.Context, string, ...string) (string, error)
	ReadIndex(context.Context, string, ...string) ([]byte, error)
}

type nativeCheckoutGit struct{}

func (nativeCheckoutGit) Resolve(ctx context.Context, directory string) (projectid.Identity, error) {
	return projectid.ResolveCheckout(ctx, directory)
}

func (nativeCheckoutGit) Observe(ctx context.Context, directory string, args ...string) (string, error) {
	return projectid.ObserveGit(ctx, directory, args...)
}

func (nativeCheckoutGit) ReadIndex(ctx context.Context, directory string, args ...string) ([]byte, error) {
	return knowledgeGitRead(ctx, directory, args...).Output()
}

func (ops CheckoutTools) git() CheckoutGit {
	if ops.Git != nil {
		return ops.Git
	}
	return nativeCheckoutGit{}
}

// CheckoutTargetExists follows symlinks and reports whether a target exists,
// matching the pinned file-or-resource resolver's path check. A rebasing error
// stays on the native path so the caller cannot accidentally invoke a helper.
func CheckoutTargetExists(directory, target string) bool {
	path, err := checkoutPath(directory, target)
	if err != nil {
		return true
	}
	_, err = os.Stat(path)
	return err == nil
}

// Read returns a UTF-8 file, optionally restricted to a one-based line range.
func Read(ctx context.Context, directory, file, lines string) (string, error) {
	text, err := readFile(ctx, directory, file, false)
	if err != nil {
		return "", err
	}
	return readTextRange(text, lines)
}

func readTextRange(text, lines string) (string, error) {
	if lines == "" {
		return text, nil
	}
	start, end, err := parseRange(lines)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	for i, line := range strings.SplitAfter(text, "\n") {
		if uint64(i+1) >= start && (end == 0 || uint64(i+1) <= end) {
			out.WriteString(line)
		}
	}
	return out.String(), nil
}

func parseRange(raw string) (uint64, uint64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, 0, fmt.Errorf("Error: --lines must be N, START:END, START:, :END, or START,END\n")
	}
	startText, endText, found := strings.Cut(raw, ":")
	if !found {
		startText, endText, found = strings.Cut(raw, ",")
	}
	if !found {
		startText, endText = raw, raw
	}
	start := uint64(1)
	var err error
	if startText != "" {
		start, err = lineNumber(startText, "start")
		if err != nil {
			return 0, 0, err
		}
	}
	end := uint64(0)
	if endText != "" && endText != "$" {
		end, err = lineNumber(endText, "end")
		if err != nil {
			return 0, 0, err
		}
	}
	if end != 0 && end < start {
		return 0, 0, fmt.Errorf("Error: --lines end is before start\n")
	}
	return start, end, nil
}

func lineNumber(value, label string) (uint64, error) {
	// Rust's unsigned integer parser accepts an optional leading plus.
	value = strings.TrimPrefix(value, "+")
	n, err := strconv.ParseUint(value, 10, strconv.IntSize)
	if err != nil {
		return 0, fmt.Errorf("Error: --lines %s must be a non-negative integer\n", label)
	}
	if n == 0 {
		return 0, fmt.Errorf("Error: --lines %s must be one-based\n", label)
	}
	return n, nil
}

// Outline returns the heading outline of a UTF-8 Markdown file.
func Outline(ctx context.Context, directory, file string) (string, error) {
	text, err := readFile(ctx, directory, file, true)
	if err != nil {
		return "", err
	}
	return outlineText(text), nil
}

func outlineText(text string) string {
	var out strings.Builder
	for _, h := range headings(text) {
		fmt.Fprintf(&out, "%s%s %s (L%d)\n", strings.Repeat("  ", h.level-1), strings.Repeat("#", h.level), h.text, h.line)
	}
	return out.String()
}

// Section returns the first case-insensitive matching heading and its section.
func Section(ctx context.Context, directory, file, section string) (string, error) {
	text, err := readFile(ctx, directory, file, true)
	if err != nil {
		return "", err
	}
	return sectionText(text, file, section)
}

func sectionText(text, file, section string) (string, error) {
	lines := markdownLines(text)
	hs := headings(text)
	for i, h := range hs {
		if !asciiEqualFold(h.text, section) {
			continue
		}
		end := len(lines)
		for _, next := range hs[i+1:] {
			if next.level <= h.level {
				end = next.line - 1
				break
			}
		}
		return strings.Join(lines[h.line-1:end], "\n") + "\n", nil
	}
	return "", fmt.Errorf("Error: in %s\n\nCaused by:\n    section '%s' not found\n", file, section)
}

func asciiEqualFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range len(a) {
		x, y := a[i], b[i]
		if x >= 'A' && x <= 'Z' {
			x += 'a' - 'A'
		}
		if y >= 'A' && y <= 'Z' {
			y += 'a' - 'A'
		}
		if x != y {
			return false
		}
	}
	return true
}

type heading struct {
	level, line int
	text        string
}

func markdownLines(text string) []string {
	if text == "" {
		return nil
	}
	endsInNewline := strings.HasSuffix(text, "\n")
	lines := strings.Split(text, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	for i := range lines {
		if i < len(lines)-1 || endsInNewline {
			lines[i] = strings.TrimSuffix(lines[i], "\r")
		}
	}
	return lines
}

func headings(text string) []heading {
	var result []heading
	var fence byte
	fenceLen := 0
	for i, line := range markdownLines(text) {
		trimmed := strings.TrimLeftFunc(line, unicode.IsSpace)
		if len(trimmed) > 0 && (trimmed[0] == '`' || trimmed[0] == '~') {
			ch := trimmed[0]
			n := 0
			for n < len(trimmed) && trimmed[n] == ch {
				n++
			}
			if n >= 3 {
				if fence == 0 {
					fence, fenceLen = ch, n
				} else if fence == ch && n >= fenceLen {
					fence = 0
				}
				continue
			}
		}
		if fence != 0 {
			continue
		}
		level := 0
		for level < len(trimmed) && trimmed[level] == '#' {
			level++
		}
		if level > 0 && level <= 6 && level < len(trimmed) && trimmed[level] == ' ' {
			result = append(result, heading{level, i + 1, strings.TrimSpace(trimmed[level+1:])})
		}
	}
	return result
}

func readFile(ctx context.Context, directory, file string, document bool) (string, error) {
	text, err := readUTF8File(ctx, directory, file)
	if err == nil {
		return text, nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return "", err
	}
	if os.IsNotExist(err) {
		if document {
			return "", fmt.Errorf("Error: no file or knowledge resource at %s\n", file)
		}
		return "", fmt.Errorf("Error: no such file, and no knowledge resource matches that name\n\nCaused by:\n    failed to read UTF-8 file %s\n", file)
	}
	if errors.Is(err, errInvalidUTF8Stream) {
		return "", fmt.Errorf("Error: failed to read UTF-8 file %s\n\nCaused by:\n    stream did not contain valid UTF-8\n", file)
	}
	if errno, ok := readErrorNumber(err); ok {
		message := errno.Error()
		if message != "" {
			message = strings.ToUpper(message[:1]) + message[1:]
		}
		return "", fmt.Errorf("Error: failed to read UTF-8 file %s\n\nCaused by:\n    %s (os error %d)\n", file, message, errno)
	}
	return "", fmt.Errorf("Error: failed to read UTF-8 file %s\n\nCaused by:\n    %v\n", file, err)
}

var errInvalidUTF8Stream = errors.New("stream did not contain valid UTF-8")

// readUTF8File is the shared path, I/O, cancellation, and encoding boundary
// for tools that consume UTF-8 files. Callers keep their own user-facing
// error formatting.
func readUTF8File(ctx context.Context, directory, file string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	path, err := checkoutPath(directory, file)
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", normalizedReadError(err)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if !utf8.Valid(data) {
		return "", errInvalidUTF8Stream
	}
	return string(data), nil
}

func normalizedReadError(err error) error {
	var pathError *os.PathError
	if !errors.As(err, &pathError) {
		return err
	}
	var original syscall.Errno
	if !errors.As(pathError.Err, &original) {
		return err
	}
	normalized, ok := readErrorNumber(err)
	if !ok || normalized == original {
		return err
	}
	return &os.PathError{Op: pathError.Op, Path: pathError.Path, Err: normalized}
}

func readErrorNumber(err error) (syscall.Errno, bool) {
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return 0, false
	}
	// Rust refuses directory handles at open on Windows. Go opens the handle,
	// then ReadFile reports ERROR_INVALID_FUNCTION rather than ACCESS_DENIED.
	if runtime.GOOS == "windows" && errno == 1 {
		var pathError *os.PathError
		if errors.As(err, &pathError) {
			if info, statErr := os.Stat(pathError.Path); statErr == nil && info.IsDir() {
				errno = syscall.Errno(5)
			}
		}
	}
	return errno, true
}
