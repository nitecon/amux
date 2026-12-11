package memory

import (
	"math"
	"testing"
)

func TestSemanticJSONPinnedEscapingAndNumbers(t *testing.T) {
	// Expected float formatting and the literal U+2028 were captured from the
	// pinned memory binary's stored JSON snapshot, not Go's JSON encoder.
	value := map[string]any{
		"text":   "line\u2028literal\\u2028<&\n",
		"values": []any{math.Copysign(0, -1), 0.0, 1.0, 1e-6, 1e-5, 1e15, 1e16, 1e20, 1e21, 1e-7, 1e-4, 1e-5, math.SmallestNonzeroFloat64, math.MaxFloat64, math.NaN()},
	}
	got, err := semanticJSON(value)
	if err != nil {
		t.Fatal(err)
	}
	want := "{\"text\":\"line\u2028literal\\\\u2028<&\\n\",\"values\":[-0.0,0.0,1.0,1e-6,0.00001,1000000000000000.0,1e+16,1e+20,1e+21,1e-7,0.0001,0.00001,5e-324,1.7976931348623157e+308,null]}"
	if string(got) != want {
		t.Fatalf("got %s\nwant %s", got, want)
	}
}
