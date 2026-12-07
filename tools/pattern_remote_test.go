package tools

import (
	"reflect"
	"testing"

	"github.com/nitecon/amux/storage"
)

func TestPatternRemoteMarkers(t *testing.T) {
	labels := PatternLabels([]string{"go", "go", "category:ignored", " "}, []string{"a", "a", "b"})
	if !reflect.DeepEqual(labels, []string{"go", "category:a", "category:b"}) {
		t.Fatalf("merged %q", labels)
	}
	visible, categories := PatternMetadata([]string{"go", "category:a", "category:a", "raw", "category: ", "category:b"})
	if !reflect.DeepEqual(visible, []string{"go", "raw"}) || !reflect.DeepEqual(categories, []string{"a", "b"}) {
		t.Fatalf("visible=%q categories=%q", visible, categories)
	}
	exact := "a"
	empty := ""
	items := []storage.PatternSummary{{ID: "one", Labels: []string{"category:a"}}, {ID: "two", Labels: []string{"category:ab"}}, {ID: "three", Labels: []string{"raw"}}}
	if out := ProjectPatternSummaries(items, &exact); len(out) != 1 || out[0].ID != "one" {
		t.Fatalf("exact filter %+v", out)
	}
	if out := ProjectPatternSummaries(items, &empty); len(out) != 0 {
		t.Fatalf("empty filter %+v", out)
	}
}
