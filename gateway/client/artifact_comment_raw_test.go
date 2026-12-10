package client

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestArtifactCommentMutationRetainsRawAndExcludesItFromMarshal(t *testing.T) {
	raw := []byte(`{"data":{"comment_id":"c"},"provenance":{"extra":9007199254740993}}`)
	var result ArtifactCommentMutation
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	saved := append([]byte(nil), result.Raw...)
	raw[0] = 'x'
	if !bytes.Equal(result.Raw, saved) {
		t.Fatal("raw response was not copied")
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(encoded, []byte(`"Raw"`)) || bytes.Contains(encoded, []byte(`"extra"`)) {
		t.Fatalf("raw response leaked into wire output: %s", encoded)
	}
}
