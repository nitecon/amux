package tools

import (
	"os"
	"path/filepath"
	"strings"
)

// checkoutFileInfo follows file aliases only when their regular-file target
// remains within the selected root. Metadata views skip unavailable entries.
func checkoutFileInfo(root, relative string) (os.FileInfo, bool) {
	full := filepath.Join(root, relative)
	info, err := os.Stat(full)
	if err != nil || !info.Mode().IsRegular() {
		return nil, false
	}
	canonical, err := resolveFilesystemPath(full)
	if err != nil || !withinDirectory(root, canonical) {
		return nil, false
	}
	return info, true
}

func fileExtension(path string) string {
	base := filepath.Base(path)
	if strings.HasPrefix(base, ".") && !strings.Contains(base[1:], ".") {
		return ""
	}
	return strings.TrimPrefix(filepath.Ext(base), ".")
}
