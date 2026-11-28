package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"

	"github.com/google/uuid"
)

type archiveFile struct {
	Path, Digest string
}

func legacyInventory(ctx context.Context, tx *sql.Tx, roots []string) (map[string]*legacyThread, []archiveFile, error) {
	threads := map[string]*legacyThread{}
	rows, err := tx.QueryContext(ctx, `SELECT id,project_ident,COALESCE(task_id,''),provider,owner_json,created_at,principal FROM amux_conversations ORDER BY id`)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var t legacyThread
		var owner string
		if err = rows.Scan(&t.ID, &t.Project, &t.Task, &t.Provider, &owner, &t.Created, &t.Principal); err != nil {
			break
		}
		if err = json.Unmarshal([]byte(owner), &t.Owner); err != nil {
			break
		}
		threads[t.ID] = &t
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return nil, nil, err
	}
	events, err := tx.QueryContext(ctx, `SELECT conversation_id,sequence,event_id,event_json,created_at,instance_id FROM amux_conversation_events ORDER BY conversation_id,sequence`)
	if err != nil {
		return nil, nil, err
	}
	for events.Next() {
		var e legacyEvent
		var raw string
		if err = events.Scan(&e.Thread, &e.Sequence, &e.ID, &raw, &e.Created, &e.Instance); err != nil {
			break
		}
		e.Event = json.RawMessage(raw)
		t := threads[e.Thread]
		if t == nil {
			err = fmt.Errorf("missing legacy thread %s", e.Thread)
			break
		}
		if err = t.add(e); err != nil {
			break
		}
	}
	if err == nil {
		err = events.Err()
	}
	events.Close()
	if err != nil {
		return nil, nil, err
	}
	var archives []archiveFile
	for _, root := range roots {
		err = filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() || filepath.Ext(d.Name()) != ".md" {
				return nil
			}
			if !d.Type().IsRegular() {
				return fmt.Errorf("archive is not a regular file: %s", path)
			}
			file, err := os.Open(path)
			if err != nil {
				return err
			}
			digest := sha256.New()
			local, err := readArchive(io.TeeReader(file, digest))
			file.Close()
			if err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
			if old := threads[local.ID]; old != nil {
				merged, err := combineMirror(*old, local)
				if err != nil {
					return fmt.Errorf("%s: %w", path, err)
				}
				*old = merged
			} else {
				threads[local.ID] = &local
			}
			archives = append(archives, archiveFile{Path: path, Digest: hex.EncodeToString(digest.Sum(nil))})
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
	}
	return threads, archives, nil
}

// Each stream retains its source sequence even if its clock moves backwards.
func inImportOrder(streams []*legacyThread, visit func(*legacyThread, legacyEvent, int64, string) error) error {
	sort.Slice(streams, func(i, j int) bool { return streams[i].ID < streams[j].ID })
	next := make([]int, len(streams))
	for sequence := int64(1); ; sequence++ {
		selected := -1
		for i, t := range streams {
			if next[i] >= len(t.Events) {
				continue
			}
			if selected < 0 || t.Events[next[i]].Created < streams[selected].Events[next[selected]].Created {
				selected = i
			}
		}
		if selected < 0 {
			return nil
		}
		source := streams[selected]
		e := source.Events[next[selected]]
		namespace, err := uuid.Parse(source.ID)
		if err != nil {
			return err
		}
		scoped := uuid.NewSHA1(namespace, []byte(e.ID)).String()
		if err := visit(source, e, sequence, scoped); err != nil {
			return err
		}
		next[selected]++
	}
}

// Accepted prompts and tool responses may already have reached a provider.
// Preserve the request and its last observed state for the next agent to inspect.
func includeUnsettledCommands(ctx context.Context, tx *sql.Tx, threads map[string]*legacyThread) error {
	exists, err := hasTable(ctx, tx, "amux_conversation_commands")
	if err != nil || !exists {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT conversation_id,id,state,request_json,target_instance_id,updated_at FROM amux_conversation_commands WHERE state IN ('queued','claimed') ORDER BY conversation_id,sequence`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var threadID, commandID, state, request, instance string
		var updated int64
		if err := rows.Scan(&threadID, &commandID, &state, &request, &instance, &updated); err != nil {
			return err
		}
		source := threads[threadID]
		if source == nil {
			return fmt.Errorf("command %s has no source conversation", commandID)
		}
		payload, err := json.Marshal(struct {
			Kind      string          `json:"kind"`
			Text      string          `json:"text"`
			Data      json.RawMessage `json:"data"`
			RequestID string          `json:"request_id"`
		}{"state", "At upgrade this command was " + state + ". Verify its effect before retrying.", json.RawMessage(request), commandID})
		if err != nil {
			return err
		}
		command, err := uuid.Parse(commandID)
		if err != nil {
			return err
		}
		id := uuid.NewSHA1(command, []byte("amux-cutover-command")).String()
		if err := source.add(legacyEvent{ID: id, Thread: threadID, Sequence: int64(len(source.Events)) + 1, Created: updated, Event: payload, Instance: instance}); err != nil {
			return err
		}
	}
	return rows.Err()
}
