//go:build !unix

package storage

import "os"

func openBoundedRegular(root *os.Root, name string) (*os.File, error) { return root.Open(name) }
