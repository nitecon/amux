//go:build !darwin && !linux && !windows

package hud

import "os"

func openWorkspacePreviewFile(root *os.Root, relative string) (*os.File, error) {
	return root.Open(relative)
}
