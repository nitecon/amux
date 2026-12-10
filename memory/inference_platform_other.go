//go:build !linux && !windows

package memory

func inferencePrepareLibrary(_ string) (func(), error) { return func() {}, nil }
