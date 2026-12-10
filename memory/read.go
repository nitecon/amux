package memory

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/nitecon/amux/storage"
)

func ValidateRecordID(id string) error {
	parsed, err := uuid.Parse(id)
	if err != nil || parsed.String() != id {
		return errors.New("memory ID must be a canonical UUID")
	}
	return nil
}

// ReadCurrent returns a live scoped record. The caller accounts for an
// accepted response separately from sync, listing and mutation preflight reads.
func ReadCurrent(ctx context.Context, store *storage.Store, project, id string) (storage.GatewayMemory, error) {
	if err := ValidateRecordID(id); err != nil {
		return storage.GatewayMemory{}, err
	}
	var record storage.GatewayMemory
	err := store.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		var found bool
		var err error
		record, found, err = tx.Memory(ctx, project, id)
		if err != nil {
			return err
		}
		if !found || record.TombstonedAt != nil {
			return ErrRecordNotFound
		}
		return nil
	})
	return record, err
}
