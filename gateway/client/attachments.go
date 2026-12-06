package client

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"

	"github.com/nitecon/amux/storage"
)

// AttachmentScheme prefixes an attachment ID inside conversation and task text.
const AttachmentScheme = "amux-attachment:"

var attachmentReference = regexp.MustCompile(AttachmentScheme + `([0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12})`)

// UploadAttachment stores a PNG or JPEG image and returns its ID.
func (c *Client) UploadAttachment(ctx context.Context, data []byte) (string, error) {
	if len(data) > storage.MaxAttachmentBytes {
		return "", storage.ErrInvalidAttachment
	}
	var attachment storage.Attachment
	input := struct {
		Data []byte `json:"data"`
	}{data}
	if err := c.do(ctx, "POST", "/v1/attachments", input, nil, &attachment); err != nil {
		return "", err
	}
	if !attachmentReference.MatchString(AttachmentScheme + attachment.ID) {
		return "", fmt.Errorf("gateway returned an invalid attachment")
	}
	return attachment.ID, nil
}

// LocalizeAttachments downloads every attachment referenced in text and
// replaces its reference with the local file path, so an agent on any host can
// open it. Paths use forward slashes so they stay valid inside JSON text. A
// reference that cannot be downloaded is left unchanged.
func (c *Client) LocalizeAttachments(ctx context.Context, text string) string {
	return attachmentReference.ReplaceAllStringFunc(text, func(reference string) string {
		id := reference[len(AttachmentScheme):]
		directory := filepath.Join(os.TempDir(), "amux-attachments")
		if existing, _ := filepath.Glob(filepath.Join(directory, id+".*")); len(existing) > 0 {
			return filepath.ToSlash(existing[0])
		}
		var attachment storage.Attachment
		if err := c.do(ctx, "GET", "/v1/attachments/"+url.PathEscape(id), nil, nil, &attachment); err != nil {
			return reference
		}
		extension := ".png"
		if attachment.MIME == "image/jpeg" {
			extension = ".jpg"
		}
		path := filepath.Join(directory, id+extension)
		if os.MkdirAll(directory, 0o700) != nil || os.WriteFile(path, attachment.Data, 0o600) != nil {
			return reference
		}
		return filepath.ToSlash(path)
	})
}
