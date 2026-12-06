package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
)

const attachmentsMigration = 51

// MaxAttachmentBytes keeps an encoded attachment inside the client wire limit.
const MaxAttachmentBytes = 3 << 20

var ErrInvalidAttachment = errors.New("attachment must be a PNG or JPEG image of at most 3 MiB")
var ErrAttachmentNotFound = errors.New("attachment not found")

// Attachment is a pasted image referenced from conversation or task text.
type Attachment struct {
	ID   string `json:"id"`
	MIME string `json:"mime"`
	Data []byte `json:"data,omitempty"`
}

func migrateAttachments(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS attachments (
 id TEXT PRIMARY KEY,
 mime TEXT NOT NULL,
 data BLOB NOT NULL,
 created_at INTEGER NOT NULL
)`); err != nil {
		return fmt.Errorf("migrate attachments: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO amux_go_migrations(version) VALUES(?)`, attachmentsMigration); err != nil {
		return fmt.Errorf("record attachments migration: %w", err)
	}
	return nil
}

// AddAttachment stores one image and returns its record without the bytes.
func (s *Store) AddAttachment(ctx context.Context, data []byte) (*Attachment, error) {
	mime := http.DetectContentType(data)
	if len(data) > MaxAttachmentBytes || (mime != "image/png" && mime != "image/jpeg") {
		return nil, ErrInvalidAttachment
	}
	attachment := &Attachment{ID: uuid.NewString(), MIME: mime}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO attachments(id,mime,data,created_at) VALUES(?,?,?,?)`, attachment.ID, mime, data, time.Now().UnixMilli()); err != nil {
		return nil, err
	}
	return attachment, nil
}

func (s *Store) Attachment(ctx context.Context, id string) (*Attachment, error) {
	attachment := &Attachment{ID: id}
	err := s.db.QueryRowContext(ctx, `SELECT mime,data FROM attachments WHERE id=?`, id).Scan(&attachment.MIME, &attachment.Data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrAttachmentNotFound
	}
	if err != nil {
		return nil, err
	}
	return attachment, nil
}
