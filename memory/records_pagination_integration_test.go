package memory_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
)

type observedMemoryPage struct {
	since    int64
	size     uint64
	tooLarge bool
}
type observingMemoryTransport struct {
	memory.RecordTransport
	pages []observedMemoryPage
}

func (o *observingMemoryTransport) PullMemories(ctx context.Context, project string, req memory.PullRequest) (*memory.PullResponse, error) {
	page, err := o.RecordTransport.PullMemories(ctx, project, req)
	o.pages = append(o.pages, observedMemoryPage{since: *req.SinceRevision, size: *req.PageSize, tooLarge: errors.Is(err, memory.ErrRecordPageTooLarge)})
	return page, err
}

func TestCurrentRecordsAdaptsOversizedPagesAndCoalescesUpdates(t *testing.T) {
	ctx := t.Context()
	store, client, _ := currentMemoryGateway(t, "large-pages")
	if err := store.InsertProject(ctx, storage.Project{Ident: "large-pages", ChannelName: "large-pages", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for i := 0; i < 4; i++ {
		content := fmt.Sprintf("record-%d:", i) + strings.Repeat("a", 1500<<10)
		typ := "user"
		response, err := client.PushMemories(ctx, "large-pages", []memory.PushItem{{Content: &content, MemoryType: &typ}})
		if err != nil || response == nil || len(response.Results) != 1 || response.Results[0].Action != "created" || response.Results[0].GatewayMemoryID == nil {
			t.Fatalf("push %d: %+v %v", i, response, err)
		}
		ids = append(ids, *response.Results[0].GatewayMemoryID)
	}
	size := uint64(500)
	since := int64(0)
	if _, err := client.PullMemories(ctx, "large-pages", memory.PullRequest{PageSize: &size, SinceRevision: &since, IncludeTombstones: true}); !errors.Is(err, memory.ErrRecordPageTooLarge) {
		t.Fatalf("large page error: %v", err)
	}
	observed := &observingMemoryTransport{RecordTransport: client}
	interleaved := &interleavedListTransport{RecordTransport: observed, client: client, project: "large-pages", updateID: ids[0], tombstoneID: ids[1]}
	records, err := memory.CurrentRecords(ctx, interleaved, "large-pages")
	if err != nil {
		t.Fatal(err)
	}
	if !interleaved.raced || len(records) != 3 {
		t.Fatalf("mutation=%v count=%d", interleaved.raced, len(records))
	}
	updatedFound := false
	for _, record := range records {
		if record.ID == ids[1] {
			t.Fatal("tombstoned record returned")
		}
		if record.ID == ids[0] {
			updatedFound = true
			if record.Content != "interleaved updated after page one" {
				t.Fatalf("stale record: %q", record.Content)
			}
		}
	}
	if !updatedFound {
		t.Fatal("updated record missing")
	}
	found, err := memory.CurrentRecord(ctx, client, "large-pages", ids[3])
	if err != nil || found.ID != ids[3] {
		t.Fatalf("lookup after adaptive pages: %+v %v", found.ID, err)
	}
	if len(observed.pages) < 2 || !observed.pages[0].tooLarge {
		t.Fatalf("expected oversized page retry: %+v", observed.pages)
	}
	for i := 1; i < len(observed.pages); i++ {
		prev, cur := observed.pages[i-1], observed.pages[i]
		if prev.tooLarge && (cur.since != prev.since || cur.size >= prev.size) {
			t.Fatalf("retry advanced cursor or did not shrink: %+v -> %+v", prev, cur)
		}
	}
}

type changingScopeTransport struct {
	memory.RecordTransport
	calls int
}

func (f *changingScopeTransport) PullMemories(_ context.Context, project string, req memory.PullRequest) (*memory.PullResponse, error) {
	f.calls++
	return &memory.PullResponse{
		ProjectIdent: project, ServerRevision: int64(f.calls),
		SinceRevision: *req.SinceRevision, NextSinceRevision: *req.SinceRevision + 1,
		HasMore:  true,
		Memories: []storage.GatewayMemory{{ID: "unstable", ProjectIdent: project, Content: "removed during pagination"}},
	}, nil
}

func TestCurrentRecordsDoesNotExposeChangingSnapshot(t *testing.T) {
	transport := &changingScopeTransport{}
	records, err := memory.CurrentRecords(t.Context(), transport, "proof")
	if err == nil || !strings.Contains(err.Error(), "snapshot changed") || len(records) != 0 || transport.calls != 4 {
		t.Fatalf("changing snapshot exposed records or retried without bound: records=%+v calls=%d err=%v", records, transport.calls, err)
	}
}

type failingPageTransport struct {
	memory.RecordTransport
	err     error
	sizes   []uint64
	cursors []int64
}

func (f *failingPageTransport) PullMemories(_ context.Context, _ string, req memory.PullRequest) (*memory.PullResponse, error) {
	f.sizes = append(f.sizes, *req.PageSize)
	f.cursors = append(f.cursors, *req.SinceRevision)
	return nil, f.err
}
func TestCurrentRecordsRetriesOnlyBoundedPageSizeErrors(t *testing.T) {
	for _, tc := range []struct {
		name        string
		err         error
		wantRetries bool
	}{{"oversized", memory.ErrRecordPageTooLarge, true}, {"unavailable", gatewayclient.ErrUnavailable, false}, {"same text without sentinel", errors.New("gateway response exceeds wire limit"), false}} {
		t.Run(tc.name, func(t *testing.T) {
			transport := &failingPageTransport{err: tc.err}
			_, err := memory.CurrentRecords(t.Context(), transport, "proof")
			if !errors.Is(err, tc.err) {
				t.Fatalf("error: %v", err)
			}
			if !tc.wantRetries && len(transport.sizes) != 1 {
				t.Fatalf("unexpected retries: %v", transport.sizes)
			}
			if tc.wantRetries {
				if len(transport.sizes) < 2 || transport.sizes[len(transport.sizes)-1] != 1 {
					t.Fatalf("did not stop at one: %v", transport.sizes)
				}
				for i := 1; i < len(transport.sizes); i++ {
					if transport.sizes[i] >= transport.sizes[i-1] || transport.cursors[i] != 0 {
						t.Fatalf("incorrect retry: %v %v", transport.sizes, transport.cursors)
					}
				}
			}
		})
	}
}
