package tools

import (
	"fmt"
	"io"
	"os"
)

func openRegularKnowledgeFile(path string) (*os.File, error) {
	file, err := openKnowledgeFile(path)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() {
		file.Close()
		return nil, fmt.Errorf("knowledge source is not a regular file: %s", path)
	}
	return file, nil
}

func readKnowledgeSource(path string) ([]byte, error) {
	file, err := openRegularKnowledgeFile(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(file)
}
