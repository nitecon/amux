// Prompt selection follows agent-tools v2.0.0 (Apache-2.0).
package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/identity/agent"
)

const promptReceiptKey = "amux_prompt_context"
const promptLimit = 5

type PromptGateway interface {
	Projects(context.Context) ([]storage.ProjectOverview, error)
	CodeIndex(context.Context, string, string) (*storage.CodeIndex, error)
	KnowledgeAccess(context.Context, string, KnowledgeAccessRequest) (*KnowledgeAccessResponse, error)
	ListPatterns(context.Context, agent.Origin, storage.PatternFilters) ([]storage.PatternSummary, error)
}
type PromptBinding struct {
	Project, Directory, ConversationID, NativeSessionID string
	Origin                                              agent.Origin
}
type PromptState struct{ knowledge, patterns map[string]struct{} }
type PromptContext struct {
	Text    string
	Receipt json.RawMessage
}
type promptReceipt struct {
	Version       int      `json:"version"`
	Conversation  string   `json:"conversation"`
	NativeSession string   `json:"native_session"`
	Session       string   `json:"session"`
	Provider      string   `json:"provider"`
	OS            string   `json:"os"`
	Knowledge     []string `json:"knowledge"`
	Patterns      []string `json:"patterns"`
}

func decodePromptReceipt(raw json.RawMessage) (*promptReceipt, bool) {
	if len(raw) == 0 || len(raw) > 65536 {
		return nil, false
	}
	var envelope map[string]json.RawMessage
	if json.Unmarshal(raw, &envelope) != nil {
		return nil, false
	}
	value, ok := envelope[promptReceiptKey]
	if !ok {
		return nil, false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(value, &fields) != nil || len(fields) != 8 {
		return nil, false
	}
	for _, key := range []string{"version", "conversation", "native_session", "session", "provider", "os", "knowledge", "patterns"} {
		if _, ok := fields[key]; !ok {
			return nil, false
		}
	}
	var r promptReceipt
	if json.Unmarshal(value, &r) != nil || r.Version != 1 || r.Conversation == "" || r.NativeSession == "" || r.Session == "" || r.Provider == "" || r.OS == "" || len(r.Knowledge) > promptLimit || len(r.Patterns) > promptLimit {
		return nil, false
	}
	if string(fields["knowledge"]) == "null" || string(fields["patterns"]) == "null" {
		return nil, false
	}
	for _, value := range []string{r.Conversation, r.NativeSession, r.Session, r.Provider, r.OS} {
		if len(value) > 4096 || !utf8.ValidString(value) {
			return nil, false
		}
	}
	knowledge := map[string]bool{}
	for _, value := range r.Knowledge {
		if knowledge[value] {
			return nil, false
		}
		knowledge[value] = true
	}
	patterns := map[string]bool{}
	for _, value := range r.Patterns {
		if patterns[value] {
			return nil, false
		}
		patterns[value] = true
	}
	for _, v := range append(append([]string{}, r.Knowledge...), r.Patterns...) {
		if v == "" || len(v) > 4096 || !utf8.ValidString(v) {
			return nil, false
		}
	}
	return &r, true
}
func (s *PromptState) Accept(raw json.RawMessage) {
	if s == nil {
		return
	}
	r, ok := decodePromptReceipt(raw)
	if !ok {
		return
	}
	if s.knowledge == nil {
		s.knowledge = map[string]struct{}{}
	}
	if s.patterns == nil {
		s.patterns = map[string]struct{}{}
	}
	for _, v := range r.Knowledge {
		s.knowledge[v] = struct{}{}
	}
	for _, v := range r.Patterns {
		s.patterns[v] = struct{}{}
	}
}
func (s *PromptState) Restore(b PromptBinding, event storage.ConversationEvent) {
	if s == nil || b.NativeSessionID == "" || event.ConversationID != b.ConversationID || event.Event.Kind != "user_message" || event.Event.SessionID != b.NativeSessionID || event.Author == nil {
		return
	}
	a := event.Author.Origin
	if a.SessionID != b.Origin.SessionID || a.Provider != b.Origin.Provider || a.OS != b.Origin.OS {
		return
	}
	r, ok := decodePromptReceipt(event.Event.Data)
	if !ok || r.Conversation != b.ConversationID || r.NativeSession != b.NativeSessionID || r.Session != b.Origin.SessionID || r.Provider != b.Origin.Provider || r.OS != b.Origin.OS {
		return
	}
	s.Accept(event.Event.Data)
}
func StripPromptReceipt(raw json.RawMessage) json.RawMessage {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil || obj == nil {
		return raw
	}
	if _, ok := obj[promptReceiptKey]; !ok {
		return raw
	}
	delete(obj, promptReceiptKey)
	if len(obj) == 0 {
		return nil
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return raw
	}
	return out
}
func promptTokens(s string) []string {
	return strings.FieldsFunc(promptLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

var promptStopwords = func() map[string]bool {
	m := map[string]bool{}
	for _, s := range strings.Fields("the and for with that this from are was were have has had not but you your our can will would should could into about then than them they what when where which how why also just make need want like use using used get got let lets please now here there some any all more most very its out over only does did doing done see look fix add run code file files new one way still sure think thing things something right okay yes going ahead actually really maybe much many each own same other because being before after again through under while both") {
		m[s] = true
	}
	return m
}()

func promptQuery(prompt, project string) []string {
	projectTerms := map[string]bool{}
	for _, v := range promptTokens(project) {
		projectTerms[v] = true
	}
	seen := map[string]bool{}
	out := []string{}
	for _, v := range promptTokens(prompt) {
		if len(v) < 3 || promptStopwords[v] || projectTerms[v] || seen[v] {
			continue
		}
		digits := true
		for _, r := range v {
			if r < '0' || r > '9' {
				digits = false
				break
			}
		}
		if digits {
			continue
		}
		seen[v] = true
		out = append(out, v)
		if len(out) == 8 {
			break
		}
	}
	return out
}
func skipPrompt(prompt string) bool {
	head := []rune(strings.TrimLeftFunc(prompt, unicode.IsSpace))
	if len(head) > 400 {
		head = head[:400]
	}
	s := string(head)
	for _, v := range []string{"<Start Agent Gateway Message Injection>", "<task-notification>", "[SYSTEM NOTIFICATION", "<system-reminder>", "<local-command-stdout>", "<command-name>"} {
		if strings.HasPrefix(s, v) {
			return true
		}
	}
	return strings.Contains(s, "[SYSTEM NOTIFICATION - NOT USER INPUT]")
}
func compactPrompt(s string, n int) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) <= n {
		return string(r)
	}
	return string(r[:n-1]) + "…"
}

func (ops CheckoutTools) promptSnapshot(ctx context.Context, g PromptGateway, b PromptBinding) (*KnowledgeSnapshot, error) {
	projects, err := g.Projects(ctx)
	if err != nil {
		return nil, err
	}
	var selected *storage.Project
	for i := range projects {
		if projects[i].Ident == b.Project {
			if selected != nil {
				return nil, fmt.Errorf("ambiguous project")
			}
			selected = &projects[i].Project
		}
	}
	if selected == nil {
		return nil, fmt.Errorf("project not found")
	}
	if selected.CanonicalRemote == nil || strings.TrimSpace(*selected.CanonicalRemote) == "" {
		return nil, fmt.Errorf("prompt knowledge requires a Git repository")
	}
	checkout, err := ops.git().Resolve(ctx, b.Directory)
	if err != nil {
		return nil, err
	}
	if err = projectid.ValidateBinding(selected.Kind, selected.CanonicalRemote, checkout); err != nil {
		return nil, err
	}
	index, err := g.CodeIndex(ctx, b.Project, checkout.ID)
	if err != nil || index == nil {
		return nil, fmt.Errorf("cached index unavailable")
	}
	if err = ValidateCodeIndex(*index, b.Project, checkout.Upstream); err != nil {
		return nil, err
	}
	if index.CheckoutID != checkout.ID {
		return nil, fmt.Errorf("checkout mismatch")
	}
	if checkout.Upstream != "" {
		head, e := ops.git().Observe(ctx, checkout.Directory, "rev-parse", "HEAD")
		if e != nil || strings.TrimSpace(head) != index.Revision {
			return nil, fmt.Errorf("index revision changed")
		}
	}
	for _, f := range index.Files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		path := filepath.Join(checkout.Directory, filepath.FromSlash(f.Path))
		resolved, e := resolveFilesystemPath(path)
		if e != nil || !knowledgeContained(checkout.Directory, resolved) {
			return nil, fmt.Errorf("invalid indexed path")
		}
		hash, e := hashIndexFile(ctx, resolved)
		if e != nil || hash != f.ContentHash {
			return nil, fmt.Errorf("indexed file changed")
		}
	}
	return ops.snapshotFromIndex(ctx, index, b.Project, b.Directory, nil, g, false)
}

// promptLower mirrors the reference's ASCII-only case folding.
func promptLower(value string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, value)
}

// Pattern summaries are bounded by native character limits, independent of the
// source hook's otherwise unbounded title and summary fields.
func promptPatterns(ctx context.Context, g PromptGateway, b PromptBinding, prompt string, seen *PromptState) (string, []string) {
	active, latest := "active", "latest"
	patterns, err := g.ListPatterns(ctx, b.Origin, storage.PatternFilters{Query: &prompt, State: &active, Version: &latest})
	if err != nil || ctx.Err() != nil {
		return "", nil
	}
	var lines, ids []string
	selected := map[string]bool{}
	for _, p := range patterns {
		if len(ids) >= promptLimit {
			break
		}
		if _, ok := seen.patterns[p.ID]; ok || selected[p.ID] || p.ID == "" || p.Slug == "" || len(p.ID) > 4096 || p.State != "active" || p.Version != "latest" {
			continue
		}
		summary := ""
		if p.Summary != nil {
			summary = *p.Summary
		}
		lines = append(lines, fmt.Sprintf("  %s [%s/%s] — %s\n  fetch: amux tools patterns get %s", compactPrompt(p.Title, 160), compactPrompt(p.Slug, 160), p.ID, compactPrompt(summary, 320), compactPrompt(p.Slug, 160)))
		ids = append(ids, p.ID)
		selected[p.ID] = true
	}
	if len(lines) == 0 {
		return "", nil
	}
	return "Relevant patterns:\n" + strings.Join(lines, "\n"), ids
}

func (ops CheckoutTools) promptKnowledgeCandidates(ctx context.Context, g PromptGateway, b PromptBinding, tokens []string) ([]KnowledgeSearchResult, map[string]int64) {
	snapshot, err := ops.promptSnapshot(ctx, g, b)
	if err != nil || ctx.Err() != nil {
		return nil, nil
	}
	quoted := make([]string, len(tokens))
	for i, t := range tokens {
		quoted[i] = `"` + t + `"`
	}
	matches, err := snapshot.Search(ctx, strings.Join(quoted, " OR "), KnowledgeSearchOptions{Limit: promptLimit * 4})
	if err != nil || ctx.Err() != nil {
		return nil, nil
	}
	counts := map[string]int64{}
	uris := make([]string, 0, len(matches))
	for _, m := range matches {
		uris = append(uris, m.Resource.URI)
	}
	if len(uris) > 0 {
		if response, e := g.KnowledgeAccess(ctx, b.Project, KnowledgeAccessRequest{Resources: uris}); e == nil && response != nil {
			for uri, v := range response.Resources {
				if v.AccessCount >= 0 {
					counts[uri] = v.AccessCount
				}
			}
		}
	}
	sort.SliceStable(matches, func(i, j int) bool {
		a, b := matches[i].Resource, matches[j].Resource
		if ar, br := knowledgeAuthorityRank(a.Authority), knowledgeAuthorityRank(b.Authority); ar != br {
			return ar < br
		}
		if ar, br := knowledgeStatusRank(a.Status), knowledgeStatusRank(b.Status); ar != br {
			return ar < br
		}
		return counts[a.URI] > counts[b.URI]
	})
	return matches, counts
}

func promptDiscriminativeTokens(tokens []string, matches []KnowledgeSearchResult) []string {
	if len(matches) < 4 {
		return tokens
	}
	var filtered []string
	for _, token := range tokens {
		hits := 0
		for _, m := range matches {
			if strings.Contains(promptLower(m.Resource.Title), token) {
				hits++
			}
		}
		if hits*2 < len(matches) {
			filtered = append(filtered, token)
		}
	}
	return filtered
}

type promptSnippet struct{ origin, uri, block string }

func promptKnowledgeSnippet(m KnowledgeSearchResult, tokens []string, access int64) (promptSnippet, bool) {
	res := m.Resource
	if res.Status == "deprecated" || res.URI == "" || len(res.URI) > 4096 {
		return promptSnippet{}, false
	}
	head := []rune(strings.TrimSpace(m.Text))
	if len(head) > 40 {
		head = head[:40]
	}
	for _, marker := range []string{"Relationships", "Exported symbols"} {
		if strings.Contains(m.Heading, marker) || strings.Contains(string(head), marker) {
			return promptSnippet{}, false
		}
	}
	title, text := promptLower(res.Title), promptLower(m.Text)
	titleHits, textHits := 0, 0
	for _, token := range tokens {
		if strings.Contains(title, token) {
			titleHits++
		} else if strings.Contains(text, token) {
			textHits++
		}
	}
	authored := res.Authority == "repository" || res.Authority == "gateway"
	if authored && titleHits+textHits < 1 || !authored && (titleHits < 1 || (titleHits+textHits < 2 && access == 0)) {
		return promptSnippet{}, false
	}
	budget := 220
	if authored {
		budget = 320
	}
	excerpt := compactPrompt(m.Text, budget)
	if !authored && len([]rune(excerpt)) < 60 {
		return promptSnippet{}, false
	}
	details, err := cardMetadata(&res)
	if err != nil {
		return promptSnippet{}, false
	}
	life := res.Status
	if details.staleAfter != nil {
		life += " stale_after=" + *details.staleAfter
	}
	trust := "unverified"
	if details.verificationCount > 0 {
		trust = "verified"
	}
	return promptSnippet{res.OriginKind + ":" + res.OriginID, res.URI, fmt.Sprintf("\n- %s [%s · %s · %s] %s\n  %s", res.Title, res.Authority, life, trust, res.URI, excerpt)}, true
}

func (ops CheckoutTools) promptKnowledge(ctx context.Context, g PromptGateway, b PromptBinding, prompt string, seen *PromptState) (string, []string) {
	tokens := promptQuery(prompt, b.Project)
	if len(tokens) == 0 || ctx.Err() != nil {
		return "", nil
	}
	matches, counts := ops.promptKnowledgeCandidates(ctx, g, b, tokens)
	if ctx.Err() != nil {
		return "", nil
	}
	tokens = promptDiscriminativeTokens(tokens, matches)
	var snippets []promptSnippet
	for _, m := range matches {
		if len(snippets) >= promptLimit {
			break
		}
		if _, ok := seen.knowledge[m.Resource.URI]; ok {
			continue
		}
		if snippet, ok := promptKnowledgeSnippet(m, tokens, counts[m.Resource.URI]); ok {
			snippets = append(snippets, snippet)
		}
	}
	sort.SliceStable(snippets, func(i, j int) bool {
		if snippets[i].origin != snippets[j].origin {
			return snippets[i].origin < snippets[j].origin
		}
		return snippets[i].uri < snippets[j].uri
	})
	return renderPromptKnowledge(snippets)
}

func renderPromptKnowledge(snippets []promptSnippet) (string, []string) {
	section := "Relevant knowledge [authority · lifecycle · trust] — full concept: knowledge_get with resource URI"
	selected := map[string]bool{}
	var ids []string
	for _, snippet := range snippets {
		if selected[snippet.uri] {
			continue
		}
		if len(section)+len(snippet.block) > 2000 {
			break
		}
		section += snippet.block
		ids = append(ids, snippet.uri)
		selected[snippet.uri] = true
	}
	if len(ids) == 0 {
		return "", nil
	}
	return section, ids
}

func BuildPromptContext(parent context.Context, g PromptGateway, b PromptBinding, prompt string, seen *PromptState) PromptContext {
	return (CheckoutTools{}).BuildPromptContext(parent, g, b, prompt, seen)
}

// BuildPromptContext selects fresh prompt context from this checkout.
func (ops CheckoutTools) BuildPromptContext(parent context.Context, g PromptGateway, b PromptBinding, prompt string, seen *PromptState) PromptContext {
	if parent == nil || parent.Err() != nil || g == nil || strings.TrimSpace(prompt) == "" || skipPrompt(prompt) || b.Project == "" || b.Directory == "" || b.ConversationID == "" || b.NativeSessionID == "" {
		return PromptContext{}
	}
	if _, err := agent.NormalizeOrigin(&b.Origin); err != nil {
		return PromptContext{}
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	if seen == nil {
		seen = &PromptState{}
	}
	patterns, patternIDs := promptPatterns(ctx, g, b, prompt, seen)
	knowledge, knowledgeIDs := ops.promptKnowledge(ctx, g, b, prompt, seen)
	if patterns == "" && knowledge == "" {
		return PromptContext{}
	}
	receipt := promptReceipt{Version: 1, Conversation: b.ConversationID, NativeSession: b.NativeSessionID, Session: b.Origin.SessionID, Provider: b.Origin.Provider, OS: b.Origin.OS, Knowledge: knowledgeIDs, Patterns: patternIDs}
	if receipt.Knowledge == nil {
		receipt.Knowledge = []string{}
	}
	if receipt.Patterns == nil {
		receipt.Patterns = []string{}
	}
	raw, err := json.Marshal(map[string]any{promptReceiptKey: receipt})
	if err != nil || len(raw) > 65536 {
		return PromptContext{}
	}
	var sections []string
	if patterns != "" {
		sections = append(sections, patterns)
	}
	if knowledge != "" {
		sections = append(sections, knowledge)
	}
	return PromptContext{Text: strings.Join(sections, "\n\n"), Receipt: raw}
}
