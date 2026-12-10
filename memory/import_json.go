package memory

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
)

// decodeImportJSON preserves numeric precision and accepts exactly one value.
func decodeImportJSON(raw []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("import metadata contains trailing data")
	}
	return value, nil
}
