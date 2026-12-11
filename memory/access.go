package memory

import (
	"context"

	"github.com/nitecon/amux/storage"
)

// AccessRef identifies an already-authorized, surfaced gateway record.
type AccessRef struct {
	Project string
	ID      string
}

// RecordAccess increments each unique surfaced record once. Callers select
// authorized projects and invoke it only for successful get or search results.
// Records deleted before the transaction are not incremented.
func RecordAccess(ctx context.Context, store *storage.Store, records []AccessRef) error {
	if len(records) == 0 {
		return nil
	}
	return store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		seen := make(map[AccessRef]struct{}, len(records))
		for _, record := range records {
			if _, ok := seen[record]; ok {
				continue
			}
			seen[record] = struct{}{}
			if _, err := tx.IncrementMemoryAccess(ctx, record.Project, record.ID); err != nil {
				return err
			}
		}
		return nil
	})
}
