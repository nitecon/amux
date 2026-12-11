package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// SaveSQLiteExport retains an already verified standalone export without
// replacing any existing file. Repeating the same backup verifies its digest.
func SaveSQLiteExport(ctx context.Context, source, destination, expectedSHA256 string) error {
	sourceAbs, err := filepath.Abs(source)
	if err != nil {
		return err
	}
	destinationAbs, err := filepath.Abs(destination)
	if err != nil {
		return err
	}
	if sourceAbs == destinationAbs {
		return errors.New("backup must differ from the source export")
	}
	if err := validateSQLiteSource(sourceAbs); err != nil {
		return err
	}
	if err := rejectSQLiteWAL(sourceAbs); err != nil {
		return err
	}
	digest, err := hashSQLiteFile(ctx, sourceAbs)
	if err != nil {
		return err
	}
	if digest != expectedSHA256 {
		return errors.New("source export changed after verification")
	}
	if err := os.MkdirAll(filepath.Dir(destinationAbs), 0700); err != nil {
		return err
	}
	output, err := os.OpenFile(destinationAbs, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, os.ErrExist) {
		if err := rejectSQLiteWAL(destinationAbs); err != nil {
			return err
		}
		if err := validateSQLiteSource(destinationAbs); err != nil {
			return err
		}
		sourceInfo, err := os.Stat(sourceAbs)
		if err != nil {
			return err
		}
		destinationInfo, err := os.Stat(destinationAbs)
		if err != nil {
			return err
		}
		if os.SameFile(sourceInfo, destinationInfo) {
			return errors.New("backup must be an independent copy of the source export")
		}
		digest, err := hashSQLiteFile(ctx, destinationAbs)
		if err != nil {
			return err
		}
		if digest != expectedSHA256 {
			return errors.New("existing backup differs from the verified export")
		}
		return nil
	}
	if err != nil {
		return err
	}
	complete := false
	defer func() {
		output.Close()
		if !complete {
			os.Remove(destinationAbs)
		}
	}()
	input, err := os.Open(sourceAbs)
	if err != nil {
		return err
	}
	defer input.Close()
	buffer := make([]byte, 128*1024)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, readErr := input.Read(buffer)
		if n > 0 {
			if _, err := output.Write(buffer[:n]); err != nil {
				return err
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	if err := output.Sync(); err != nil {
		return err
	}
	if err := output.Close(); err != nil {
		return err
	}
	digest, err = hashSQLiteFile(ctx, destinationAbs)
	if err != nil {
		return err
	}
	if digest != expectedSHA256 {
		return errors.New("backup does not match the verified export")
	}
	if err := rejectSQLiteWAL(sourceAbs); err != nil {
		return err
	}
	digest, err = hashSQLiteFile(ctx, sourceAbs)
	if err != nil {
		return err
	}
	if digest != expectedSHA256 {
		return fmt.Errorf("source export changed while saving backup")
	}
	complete = true
	return nil
}
