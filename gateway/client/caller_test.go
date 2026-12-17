package client

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/worker/identity/agent"
)

func TestWithCallerAttachesTheBoundOriginToUnattributedCalls(t *testing.T) {
	origin := agent.Origin{SessionID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", InstanceID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", Provider: "claude", OS: "linux"}
	var sessions []string
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		session := r.Header.Get("X-Agent-Session-Id")
		if session != "" && (r.Header.Get("X-Agent-Instance-Id") != origin.InstanceID || r.Header.Get("X-Agent-Provider") != "claude" || r.Header.Get("X-Agent-OS") != "linux") {
			t.Errorf("incomplete origin: %v", r.Header)
		}
		sessions = append(sessions, session+r.Header.Get("X-Agent-Conversation-Id"))
		switch r.URL.Path {
		case "/v1/patterns":
			if want := map[bool]string{true: "cccccccc-cccc-4ccc-8ccc-cccccccccccc"}[session != ""]; r.Header.Get("X-Agent-Conversation-Id") != want {
				t.Errorf("pattern conversation = %q, want %q", r.Header.Get("X-Agent-Conversation-Id"), want)
			}
			author := "user"
			if id := r.Header.Get("X-Agent-Id"); id != "" {
				author = id
			}
			_, _ = fmt.Fprintf(w, `{"id":"p1","slug":"p","author":%q}`, author)
		default:
			_, _ = fmt.Fprint(w, `{"memories":[]}`)
		}
	}))
	defer host.Close()
	plain, err := New(host.URL, "key", nil)
	if err != nil {
		t.Fatal(err)
	}
	bound := plain.WithCaller(&origin, "cccccccc-cccc-4ccc-8ccc-cccccccccccc")
	ctx := context.Background()
	for _, client := range []*Client{plain, bound, plain.WithCaller(nil, ""), plain.WithCaller(&agent.Origin{SessionID: "incomplete"}, "ignored")} {
		if _, err := client.SearchMemories(ctx, "demo", memory.SearchFilters{}); err != nil {
			t.Fatal(err)
		}
	}
	if fmt.Sprint(sessions) != fmt.Sprint([]string{"", origin.SessionID + "cccccccc-cccc-4ccc-8ccc-cccccccccccc", "", ""}) {
		t.Fatalf("sessions=%q", sessions)
	}
	created, err := bound.CreateStandalonePattern(ctx, PatternCreate{Title: "P", Body: "one"}, nil)
	if err != nil || created.Author != origin.SessionID {
		t.Fatalf("bound publish=%+v %v", created, err)
	}
	if created, err = plain.CreateStandalonePattern(ctx, PatternCreate{Title: "P", Body: "one"}, nil); err != nil || created.Author != "user" {
		t.Fatalf("human publish=%+v %v", created, err)
	}
}
