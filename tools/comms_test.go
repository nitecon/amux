package tools

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nitecon/amux/storage"
)

func TestCommsBindingAndMetadata(t *testing.T) {
	for _, key := range []string{"AMUX_GATEWAY_PROJECT", "AMUX_AGENT_SESSION_ID", "AMUX_AGENT_INSTANCE_ID", "AMUX_AGENT_PROVIDER", "AMUX_AGENT_OS"} {
		t.Setenv(key, "")
	}
	if _, _, err := NativeSessionContext(t.Context(), "demo", "", true); err == nil {
		t.Fatal("missing native binding accepted")
	}
	if project, origin, err := NativeSessionContext(t.Context(), "demo", "", false); err != nil || project != "demo" || origin != nil {
		t.Fatalf("standalone read: %q %+v %v", project, origin, err)
	}
	t.Setenv("AMUX_AGENT_SESSION_ID", "partial")
	if project, _, err := NativeSessionContext(t.Context(), "demo", "", false); err != nil || project != "demo" {
		t.Fatalf("read with partial environment: %q %v", project, err)
	}
	t.Setenv("AMUX_GATEWAY_PROJECT", "demo")
	t.Setenv("AMUX_AGENT_SESSION_ID", "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa")
	t.Setenv("AMUX_AGENT_INSTANCE_ID", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb")
	t.Setenv("AMUX_AGENT_PROVIDER", "codex")
	t.Setenv("AMUX_AGENT_OS", "linux")
	if _, _, err := NativeSessionContext(t.Context(), "other", "", true); err == nil {
		t.Fatal("cross-project binding accepted")
	}
	if _, _, err := NativeSessionContext(t.Context(), "", "cccccccc-cccc-4ccc-8ccc-cccccccccccc", true); err == nil {
		t.Fatal("foreign agent accepted")
	}
	if p, o, err := NativeSessionContext(t.Context(), "", "", true); err != nil || p != "demo" || o.SessionID != "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa" {
		t.Fatalf("bound: %q %+v %v", p, o, err)
	}
	if _, _, err := NativeSessionContext(t.Context(), "", "AAAAAAAA-AAAA-4AAA-8AAA-AAAAAAAAAAAA", true); err != nil {
		t.Fatalf("canonical equivalent identity: %v", err)
	}
	empty, stamp := "", "9007199254740993"
	_, host, at, err := CommsMetadata(nil, &empty, &stamp)
	if err != nil || host == nil || *host != "" || at == nil || *at != 9007199254740993 {
		t.Fatalf("metadata host=%v at=%v err=%v", host, at, err)
	}
	for _, raw := range []string{`9007199254740993`, `"2026-01-01T01:00:00+01:00"`} {
		if _, err := ProjectMessageEventTime(json.RawMessage(raw)); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
	}
	if _, err := ProjectMessageEventTime(json.RawMessage(`1.5`)); err == nil {
		t.Fatal("fractional event accepted")
	}
}
func TestRenderMessageThreadsCRLFAndSubject(t *testing.T) {
	subject := "Subject"
	list := storage.ProjectMessageThreadList{Threads: []storage.ProjectMessageThreadSummary{{ID: 1, AuthorKind: "human", State: "open", Preview: "first\r\nsecond"}, {ID: 2, AuthorKind: "human", State: "open", Preview: "ignored\r\nnext", Subject: &subject}}}
	got := RenderMessageThreads(list)
	if strings.Contains(got, "\r") || !strings.Contains(got, "first\n") || !strings.Contains(got, "Subject\n") {
		t.Fatalf("render=%q", got)
	}
}

func TestRenderCommsWhoamiRedactsGatewayURL(t *testing.T) {
	got := RenderCommsWhoami("demo", nil, "https://user:secret@example.test:443/path?token=secret#private", false)
	if strings.Contains(got, "secret") || strings.Contains(got, "private") || !strings.Contains(got, "https://example.test:443/path") || !strings.Contains(got, "NOT configured") {
		t.Fatalf("whoami=%q", got)
	}
}
