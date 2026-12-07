package storage

import (
	"os"
	"path/filepath"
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

// WriteKnowledgeImportFile writes one importer-owned file beneath a checkout.
func WriteKnowledgeImportFile(root, name string, data []byte) error {
	r, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer r.Close()
	if err := r.MkdirAll(filepath.Dir(name), 0755); err != nil {
		return err
	}
	f, err := r.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0644)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	return closeErr
}

// RemoveKnowledgeImportFile removes a previously verified importer-owned file.
func RemoveKnowledgeImportFile(root, name string) error {
	r, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer r.Close()
	return r.Remove(name)
}
