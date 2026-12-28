package client

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	server "github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/storage"
)

func TestAttachmentsRealServerUploadAndLocalize(t *testing.T) {
	ctx := context.Background()
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "attachments.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	handler, err := server.NewHandler(store, "secret")
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(handler)
	defer host.Close()
	client, err := New(host.URL, "secret", nil)
	if err != nil {
		t.Fatal(err)
	}
	var picture bytes.Buffer
	if err := png.Encode(&picture, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}

	if _, err := client.UploadAttachment(ctx, []byte("plain text")); err == nil {
		t.Fatal("non-image upload was accepted")
	}
	id, err := client.UploadAttachment(ctx, picture.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(filepath.Join(os.TempDir(), "amux-attachments", id+".png")) })

	missing := AttachmentScheme + "00000000-0000-0000-0000-000000000000"
	text := client.LocalizeAttachments(ctx, "Item_paste-1: "+AttachmentScheme+id+"\nItem_paste-2: "+missing)
	lines := strings.Split(text, "\n")
	path := strings.TrimPrefix(lines[0], "Item_paste-1: ")
	if stored, err := os.ReadFile(path); err != nil || !bytes.Equal(stored, picture.Bytes()) {
		t.Fatalf("localized path %q does not hold the uploaded image: %v", path, err)
	}
	if strings.Contains(path, `\`) || lines[1] != "Item_paste-2: "+missing {
		t.Fatalf("unexpected localized text %q", text)
	}
}
