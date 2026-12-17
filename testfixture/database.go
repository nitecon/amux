package testfixture

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
)

// CloneDatabase returns an opener for fresh test databases. It migrates one
// empty database per test binary and gives every caller a separate file.
// Reopen an existing database with the original opener.
func CloneDatabase[T io.Closer](open func(context.Context, string) (T, error)) func(context.Context, string) (T, error) {
	return CloneSeededDatabase(open, nil)
}

// CloneSeededDatabase populates the template before taking the snapshot.
// Each caller gets the same initial data in its own database.
// Closing the template must flush all database contents to the main file.
func CloneSeededDatabase[T io.Closer](open func(context.Context, string) (T, error), seed func(context.Context, T) error) func(context.Context, string) (T, error) {
	snapshot := sync.OnceValues(func() ([]byte, error) {
		dir, err := os.MkdirTemp("", "amux-test-db-")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(dir)
		path := filepath.Join(dir, "template.db")
		ctx := context.Background()
		db, err := open(ctx, path)
		if err != nil {
			return nil, err
		}
		if seed != nil {
			err = seed(ctx, db)
		}
		if err := errors.Join(err, db.Close()); err != nil {
			return nil, err
		}
		return os.ReadFile(path)
	})
	return func(ctx context.Context, path string) (T, error) {
		var zero T
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		data, err := snapshot()
		if err != nil {
			return zero, err
		}
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return zero, err
		}
		_, writeErr := file.Write(data)
		if err := errors.Join(writeErr, file.Close()); err != nil {
			return zero, err
		}
		return open(ctx, path)
	}
}
