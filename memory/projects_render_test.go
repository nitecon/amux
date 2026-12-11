package memory

import "testing"

func TestRenderProjectsEscapesAndOrdersLiveCounts(t *testing.T) {
	if got := RenderProjects(nil, "demo"); got != `<projects count="0"/>` {
		t.Fatalf("empty=%q", got)
	}
	input := []Project{{ProjectIdent: "other<&\"", MemoryCount: 1}, {ProjectIdent: "dead", MemoryCount: 0}, {ProjectIdent: "demo", MemoryCount: 2}}
	want := "<projects count=\"2\">\n*demo (2)\n other&lt;&amp;&#34; (1)\n</projects>"
	if got := RenderProjects(input, "demo"); got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	if input[0].ProjectIdent != "other<&\"" {
		t.Fatal("input mutated")
	}
}
