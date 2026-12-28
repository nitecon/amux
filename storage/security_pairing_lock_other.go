//go:build !linux && !darwin && !windows

package storage

import "os"

func tryPairingFileLock(*os.File) error { return pairingLockUnsupported() }

func fileLockBusy(err error) bool { return false }
