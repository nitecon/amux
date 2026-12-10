package memory

import (
	"fmt"
	"html"
	"sort"
	"strings"
)

// RenderProjects formats the gateway's live project inventory. Empty projects
// are omitted, matching the reference's durable-record visibility rule.
// The light-XML layout follows agent-memory v1.13.11 (Apache-2.0).
func RenderProjects(projects []Project, current string) string {
	rows := make([]Project, 0, len(projects))
	for _, p := range projects {
		if p.MemoryCount > 0 {
			rows = append(rows, p)
		}
	}
	if len(rows) == 0 {
		return `<projects count="0"/>`
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].MemoryCount > rows[j].MemoryCount })
	var out strings.Builder
	fmt.Fprintf(&out, "<projects count=\"%d\">\n", len(rows))
	for _, p := range rows {
		marker := " "
		if p.ProjectIdent == current {
			marker = "*"
		}
		fmt.Fprintf(&out, "%s%s (%d)\n", marker, html.EscapeString(p.ProjectIdent), p.MemoryCount)
	}
	out.WriteString("</projects>")
	return out.String()
}
