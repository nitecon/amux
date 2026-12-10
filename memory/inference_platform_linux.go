package memory

import (
	"debug/elf"
	"fmt"
	"os"
)

// glibc dlopen from a static executable crashed inside ORT initialization in
// the Linux proof. Reject it before entering the native loader.
func inferencePrepareLibrary(_ string) (func(), error) {
	executable, err := os.Executable()
	if err != nil {
		return nil, err
	}
	f, err := elf.Open(executable)
	if err != nil {
		return nil, fmt.Errorf("inspect executable: %w", err)
	}
	defer f.Close()
	for _, p := range f.Progs {
		if p.Type == elf.PT_INTERP {
			return func() {}, nil
		}
	}
	return nil, fmt.Errorf("memory inference requires a dynamically linked Linux executable")
}
