package memory

import (
	"fmt"
	"golang.org/x/sys/windows"
)

func inferencePrepareLibrary(path string) (func(), error) {
	// The SDK subsequently opens this same absolute path. Loading it first with
	// restricted search flags makes its dependencies resolve from its own folder
	// and System32 without changing process-wide DLL search settings.
	h, err := windows.LoadLibraryEx(path, 0, windows.LOAD_LIBRARY_SEARCH_DLL_LOAD_DIR|windows.LOAD_LIBRARY_SEARCH_SYSTEM32)
	if err != nil {
		return nil, fmt.Errorf("load ONNX Runtime: %w", err)
	}
	return func() { _ = windows.FreeLibrary(h) }, nil
}
