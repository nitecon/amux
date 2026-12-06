//go:build !unix

package tools

import "os"

func openKnowledgeFile(path string) (*os.File, error) { return os.Open(path) }
