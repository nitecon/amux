package storage

import (
	"os"
)

// ReadKnowledgeImportFile loads one file beneath an already validated checkout.
func ReadKnowledgeImportFile(root, name string) ([]byte, error) {
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return r.ReadFile(name)
}
