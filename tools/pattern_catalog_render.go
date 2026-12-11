// Pattern catalog presentation follows agent-tools v2.0.0 (Apache-2.0).
package tools

import (
	"fmt"
	"strings"

	"github.com/nitecon/amux/storage"
)

func RenderPatternSummaries(items []storage.PatternSummary, category *string) string {
	rows := ProjectPatternSummaries(items, category)
	if len(rows) == 0 {
		return "(no patterns)\n"
	}
	var b strings.Builder
	for _, p := range rows {
		fmt.Fprintf(&b, "[%s] %s (%s, version=%s, state=%s)", p.ID, p.Title, p.Slug, p.Version, p.State)
		if len(p.Labels) > 0 {
			fmt.Fprintf(&b, " [%s]", strings.Join(p.Labels, ","))
		}
		if len(p.Categories) > 0 {
			fmt.Fprintf(&b, " categories=%s", strings.Join(p.Categories, ","))
		}
		b.WriteByte('\n')
		if p.Summary != nil && strings.TrimSpace(*p.Summary) != "" {
			fmt.Fprintf(&b, "  %s\n", *p.Summary)
		}
	}
	return b.String()
}
func RenderPattern(p storage.Pattern) string {
	labels, categories := PatternMetadata(p.Labels)
	body := p.Body
	if !strings.HasSuffix(body, "\n") {
		body += "\n"
	}
	return fmt.Sprintf("%s (%s)\nid: %s\nversion: %s\nstate: %s\nlabels: %s\ncategories: %s\n\n%s", p.Title, p.Slug, p.ID, p.Version, p.State, strings.Join(labels, ", "), strings.Join(categories, ", "), body)
}
func RenderPatternComments(items []storage.PatternComment) string {
	if len(items) == 0 {
		return "(no comments)\n"
	}
	var b strings.Builder
	for _, p := range items {
		fmt.Fprintf(&b, "[%d] %s (%s): %s\n", p.CreatedAt, p.Author, p.AuthorType, p.Content)
	}
	return b.String()
}
func RenderPatternMutation(action string, p storage.Pattern) string {
	return fmt.Sprintf("%s pattern %s (%s, version=%s, state=%s)\n", action, p.ID, p.Slug, p.Version, p.State)
}
