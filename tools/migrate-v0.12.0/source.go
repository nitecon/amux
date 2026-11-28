// The old on-disk representations belong exclusively to the cutover tool.
package main

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/google/uuid"
	"github.com/nitecon/amux/identity/agent"
)

type legacyThread struct {
	Principal string        `json:"-"`
	ID        string        `json:"id"`
	Project   string        `json:"project_ident"`
	Task      string        `json:"task_id"`
	Provider  string        `json:"provider"`
	Owner     agent.Origin  `json:"owner"`
	Created   int64         `json:"created_at"`
	Events    []legacyEvent `json:"-"`
}

type legacyEvent struct {
	ID       string          `json:"id"`
	Thread   string          `json:"conversation_id"`
	Sequence int64           `json:"sequence"`
	Created  int64           `json:"created_at"`
	Event    json.RawMessage `json:"event"`
	Instance string          `json:"-"`
	Author   string          `json:"-"`
}

func validID(s string) bool {
	id, err := uuid.Parse(s)
	return err == nil && id != uuid.Nil && id.String() == s
}

func (t *legacyThread) add(event legacyEvent) error {
	if !validID(event.ID) || event.Thread != t.ID || event.Sequence != int64(len(t.Events))+1 {
		return fmt.Errorf("thread %s: invalid identity or sequence at entry %d", t.ID, len(t.Events)+1)
	}
	var kind struct {
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal(event.Event, &kind); err != nil || kind.Kind == "" {
		return fmt.Errorf("thread %s: invalid event payload at sequence %d", t.ID, event.Sequence)
	}
	t.Events = append(t.Events, event)
	return nil
}

func readArchive(reader io.Reader) (legacyThread, error) {
	var thread legacyThread
	seen := make(map[string]bool)
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), 16<<20)
	for scanner.Scan() {
		line, ok := strings.CutPrefix(scanner.Text(), "<!-- amux:")
		if !ok {
			continue
		}
		line, ok = strings.CutSuffix(line, " -->")
		if !ok {
			return thread, errors.New("incomplete archive record")
		}
		raw, err := base64.RawStdEncoding.DecodeString(line)
		if err != nil {
			return thread, err
		}
		if thread.ID == "" {
			var header struct{ Info legacyThread }
			if err := json.Unmarshal(raw, &header); err != nil {
				return thread, err
			}
			thread = header.Info
			if !validID(thread.ID) || thread.Project == "" || thread.Provider == "" || (thread.Task != "" && !validID(thread.Task)) {
				return thread, errors.New("invalid archive header")
			}
			continue
		}
		var event legacyEvent
		if err := json.Unmarshal(raw, &event); err != nil {
			return thread, err
		}
		if seen[event.ID] {
			return thread, fmt.Errorf("thread %s repeats event ID %s", thread.ID, event.ID)
		}
		seen[event.ID] = true
		event.Instance = thread.Owner.InstanceID
		if err := thread.add(event); err != nil {
			return thread, err
		}
	}
	if err := scanner.Err(); err != nil {
		return thread, err
	}
	if thread.ID == "" {
		return thread, errors.New("missing archive header")
	}
	return thread, nil
}

// A local archive and gateway log of one execution can assign different event
// IDs to the very same append. Keep gateway IDs for their common prefix. Stop
// on divergence rather than guessing whether a repeated tool call was retried.
func combineMirror(server, local legacyThread) (legacyThread, error) {
	if server.ID != local.ID || server.Task != local.Task || server.Project != local.Project || server.Provider != local.Provider {
		return server, errors.New("archive identity differs from server thread")
	}
	cursor := 0
	for _, event := range local.Events {
		// Gateways generated ownership events themselves; worker archives only
		// contain events produced by their provider session.
		for cursor < len(server.Events) {
			var metadata struct{ Kind string }
			if err := json.Unmarshal(server.Events[cursor].Event, &metadata); err != nil {
				return server, err
			}
			if metadata.Kind != "owner_handoff" {
				break
			}
			cursor++
		}
		if cursor == len(server.Events) {
			event.Sequence = int64(cursor + 1)
			if err := server.add(event); err != nil {
				return server, err
			}
			cursor++
			continue
		}
		var a, b bytes.Buffer
		if err := json.Compact(&a, server.Events[cursor].Event); err != nil {
			return server, err
		}
		if err := json.Compact(&b, event.Event); err != nil {
			return server, err
		}
		if !bytes.Equal(a.Bytes(), b.Bytes()) {
			return server, fmt.Errorf("archive and server thread %s diverge at local sequence %d (gateway sequence %d)", server.ID, event.Sequence, cursor+1)
		}
		cursor++
	}
	return server, nil
}
