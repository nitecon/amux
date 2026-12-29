package chat

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestGroupRecovery(t *testing.T) {
	item := func(id, status, phase string) Item {
		kind := "state"
		if status == "worker_failed" {
			kind = "error"
		}
		return Item{ID: id, Kind: kind, Status: status, Text: id, Details: json.RawMessage(fmt.Sprintf(`{"phase":%q}`, phase))}
	}
	down := item("down", "worker_disconnected", "gateway_stream")
	failed := item("failed", "worker_failed", "provider_start")
	message := Item{ID: "message", Kind: "message", Text: "hello"}
	tests := []struct {
		name     string
		items    []Item
		resolved bool
	}{
		{name: "unresolved gateway", items: []Item{down}},
		{name: "matching gateway recovers across messages", items: []Item{down, message, item("up", "worker_connected", "gateway_stream")}, resolved: true},
		{name: "other gateway channel cannot recover", items: []Item{down, item("up", "worker_connected", "gateway_append")}},
		{name: "provider cannot recover gateway", items: []Item{down, item("up", "worker_connected", "provider_start")}},
		{name: "gateway cannot recover provider", items: []Item{failed, item("up", "worker_connected", "gateway_stream")}},
		{name: "provider recovers failed startup", items: []Item{failed, item("up", "worker_connected", "provider_start")}, resolved: true},
		{name: "mixed block needs both recoveries", items: []Item{down, failed, item("up", "worker_connected", "gateway_stream")}},
		{name: "mixed block recovered", items: []Item{down, failed, item("gateway", "worker_connected", "gateway_stream"), item("provider", "worker_connected", "provider_start")}, resolved: true},
		{name: "new failure after recovery stays visible", items: []Item{item("up", "worker_connected", "gateway_stream"), down}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			blocks := Group(tt.items)
			for _, block := range blocks {
				if block.Failed && block.Resolved != tt.resolved {
					t.Errorf("Group() resolved\n Recv: %#v\n Want %#v", block.Resolved, tt.resolved)
				}
			}
			if got := blocks[len(blocks)-1].LastEventID; got != tt.items[len(tt.items)-1].ID {
				t.Errorf("Group() last event\n Recv: %#v\n Want %#v", got, tt.items[len(tt.items)-1].ID)
			}
		})
	}
}

func TestGroup(t *testing.T) {
	const missing = "initialize Claude stream protocol: Claude native session is missing: 1c5858c8"
	next := 0
	id := func() string { next++; return fmt.Sprint("e", next) }
	starting := func(phase string) Item {
		return Item{ID: id(), Kind: "state", Status: "worker_starting", Text: "Agent starting: " + phase}
	}
	connected := func() Item {
		return Item{ID: id(), Kind: "state", Status: "worker_connected", Text: "Agent process connected"}
	}
	failed := func(phase, cause string) Item {
		return Item{ID: id(), Kind: "error", Status: "worker_failed", Text: "Agent " + phase + " failed: " + cause}
	}
	stopped := func(cause, delay string) Item {
		return Item{ID: id(), Kind: "error", Text: "Fleet conversation stopped: " + cause + ". Retry in " + delay + ". Use amux fleet close --project amux --conversation d34244d7 to stop this agent chat."}
	}
	attempt := func(cause, delay string) []Item {
		return []Item{starting("connect"), starting("checkout"), starting("preload"), starting("provider_start"), failed("provider_start", cause+"\nprovider stderr: No conversation found"), stopped(cause, delay)}
	}
	join := func(groups ...[]Item) []Item {
		var items []Item
		for _, group := range groups {
			items = append(items, group...)
		}
		return items
	}
	message := Item{ID: "m", Kind: "message", Role: "user", Text: "hello"}
	tool := Item{ID: "t", Kind: "tool", ToolCallID: "t"}
	silent := Item{ID: "silent", Kind: "state", Status: "message_stop"}
	type block struct {
		Kind, Title, Status string
		Failed              bool
		Steps, Notes        []string
	}
	failedSteps := []string{"done     Agent starting: connect", "done     Agent starting: checkout", "done     Agent starting: preload", "failed   Agent starting: provider_start"}
	tests := []struct {
		name     string
		items    []Item
		want     []block
		wantText string
	}{
		{name: "empty transcript", want: []block{}},
		{name: "other items pass through", items: []Item{message, tool}, want: []block{{Kind: "message"}, {Kind: "tool"}}},
		{name: "items without text are dropped", items: []Item{silent, message, silent}, want: []block{{Kind: "message"}}},
		{
			name:  "startup in progress",
			items: []Item{starting("connect"), starting("checkout")},
			want:  []block{{Kind: "system", Title: "Agent starting", Status: "checkout…", Steps: []string{"done     Agent starting: connect", "running  Agent starting: checkout"}}},
		},
		{
			name:  "finished startup is one block",
			items: []Item{starting("connect"), starting("checkout"), silent, starting("preload"), starting("provider_start"), connected()},
			want: []block{{Kind: "system", Title: "Agent started", Status: "5 steps", Steps: []string{
				"done     Agent starting: connect", "done     Agent starting: checkout", "done     Agent starting: preload", "done     Agent starting: provider_start", "done     Agent process connected"}}},
		},
		{
			name:  "single event",
			items: []Item{{ID: "stop", Kind: "state", Status: "worker_stopped", Text: "Agent stopped"}},
			want:  []block{{Kind: "system", Title: "Agent stopped", Steps: []string{"done     Agent stopped"}}},
		},
		{
			name:  "a message splits system blocks",
			items: []Item{starting("connect"), message, connected()},
			want: []block{
				{Kind: "system", Title: "Agent starting", Status: "connect…", Steps: []string{"running  Agent starting: connect"}},
				{Kind: "message"},
				{Kind: "system", Title: "Agent started", Steps: []string{"done     Agent process connected"}},
			},
		},
		{
			name:     "failed attempt is one error block",
			items:    attempt(missing, "8m0s"),
			want:     []block{{Kind: "system", Failed: true, Title: missing, Status: "next retry in 8m0s", Steps: failedSteps, Notes: []string{"Retry in 8m0s"}}},
			wantText: "Agent provider_start failed: " + missing + "\nprovider stderr: No conversation found\n\nFleet conversation stopped: " + missing + ". Retry in 8m0s. Use amux fleet close --project amux --conversation d34244d7 to stop this agent chat.",
		},
		{
			name:  "repeated failure merges across retry delays",
			items: join(attempt(missing, "2m0s"), attempt(missing, "4m0s"), attempt(missing, "8m0s"), attempt(missing, "15m0s"), attempt(missing, "15m0s")),
			want:  []block{{Kind: "system", Failed: true, Title: missing, Status: "failed 5 times · next retry in 15m0s", Steps: failedSteps, Notes: []string{"Retry in 2m0s", "Retry in 4m0s", "Retry in 8m0s", "Retry in 15m0s"}}},
		},
		{
			name:  "different failures stay apart",
			items: join(attempt(missing, "2m0s"), attempt("checkout is locked", "4m0s"), attempt("checkout is locked", "8m0s")),
			want: []block{
				{Kind: "system", Failed: true, Title: missing, Status: "next retry in 2m0s", Steps: failedSteps, Notes: []string{"Retry in 2m0s"}},
				{Kind: "system", Failed: true, Title: "checkout is locked", Status: "failed 2 times · next retry in 8m0s", Steps: failedSteps, Notes: []string{"Retry in 4m0s", "Retry in 8m0s"}},
			},
		},
		{
			name:  "recovery after a failure starts a new block",
			items: join(attempt(missing, "2m0s"), []Item{starting("connect"), connected()}),
			want: []block{
				{Kind: "system", Failed: true, Title: missing, Status: "next retry in 2m0s", Steps: failedSteps, Notes: []string{"Retry in 2m0s"}},
				{Kind: "system", Title: "Agent started", Status: "2 steps", Steps: []string{"done     Agent starting: connect", "done     Agent process connected"}},
			},
		},
		{
			name: "gateway interruption is an error and its recovery is not",
			items: []Item{
				{ID: "down", Kind: "state", Status: "worker_disconnected", Text: "Gateway connection interrupted: EOF"},
				{ID: "up", Kind: "state", Status: "worker_connected", Text: "Gateway connection established"},
			},
			want: []block{
				{Kind: "system", Failed: true, Title: "Gateway connection interrupted: EOF"},
				{Kind: "system", Title: "Gateway connection established", Steps: []string{"done     Gateway connection established"}},
			},
		},
		{
			name:  "long failure reason is cut to one short line",
			items: []Item{{ID: "long", Kind: "error", Text: strings.Repeat("x", 120) + "\nsecond line"}},
			want:  []block{{Kind: "system", Failed: true, Title: strings.Repeat("x", 79) + "…"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			grouped := Group(tt.items)
			got := []block{}
			for _, item := range grouped {
				if item.Kind != "system" {
					got = append(got, block{Kind: item.Kind})
					continue
				}
				got = append(got, block{item.Kind, item.Title, item.Status, item.Failed, item.Steps, item.Notes})
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Group()\n Recv: %#v\n Want %#v", got, tt.want)
			}
			if tt.wantText != "" && grouped[0].Text != tt.wantText {
				t.Errorf("Group() error text\n Recv: %#v\n Want %#v", grouped[0].Text, tt.wantText)
			}
			if lines := Lines(grouped); lines != len(tt.want) {
				t.Errorf("Lines(Group())\n Recv: %#v\n Want %#v", lines, len(tt.want))
			}
			if len(tt.items) > 0 && len(grouped) > 0 && grouped[0].Kind == "system" && grouped[0].ID != tt.items[0].ID {
				t.Errorf("Group() block ID\n Recv: %#v\n Want %#v", grouped[0].ID, tt.items[0].ID)
			}
		})
	}
}
