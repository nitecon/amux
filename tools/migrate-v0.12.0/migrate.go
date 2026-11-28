package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"github.com/nitecon/amux/identity/agent"
)

// Standalone archives lacking an enrolled legacy session need an explicit
// operator mapping. Task IDs and project IDs always come from the source.
type standaloneMapping struct {
	AgentID   string `json:"agent_id"`
	Principal string `json:"principal"`
}
type destination struct {
	ID, Project, Task, Provider, Principal string
	Sources                                []*legacyThread
}

func planImport(ctx context.Context, tx *sql.Tx, threads map[string]*legacyThread, mappings map[string]standaloneMapping) ([]destination, error) {
	groups := map[string]*destination{}
	for _, source := range threads {
		id := source.Task
		principal := source.Principal
		if id != "" {
			var project string
			if err := tx.QueryRowContext(ctx, "SELECT project_ident FROM tasks WHERE id=?", id).Scan(&project); err != nil {
				return nil, fmt.Errorf("task %s: %w", id, err)
			}
			if project != source.Project {
				return nil, fmt.Errorf("task %s belongs to another project", id)
			}
		} else {
			mapping, explicit := mappings[source.ID]
			if explicit {
				id = mapping.AgentID
				if mapping.Principal != "" {
					if principal != "" && principal != mapping.Principal {
						return nil, fmt.Errorf("source %s principal differs from recorded grant", source.ID)
					}
					principal = mapping.Principal
				}
			} else {
				if err := tx.QueryRowContext(ctx, "SELECT agent_id FROM amux_agent_sessions WHERE project_ident=? AND session_id=?", source.Project, source.Owner.SessionID).Scan(&id); err != nil {
					return nil, fmt.Errorf("resolve standalone source %s by enrolled machine/project/provider/slot or supply its verified mapping: %w", source.ID, err)
				}
			}
			var project, provider, machine string
			if err := tx.QueryRowContext(ctx, "SELECT project_ident,provider,machine_id FROM amux_agents WHERE id=?", id).Scan(&project, &provider, &machine); err != nil {
				return nil, fmt.Errorf("resolve agent for source %s: %w", source.ID, err)
			}
			if principal == "" {
				principal = machine
			}
			if project != source.Project || provider != source.Provider || principal == "" || principal != machine {
				return nil, fmt.Errorf("source %s needs its original project, provider and enrolled principal", source.ID)
			}
		}
		if !validID(id) {
			return nil, fmt.Errorf("invalid destination UUID for source %s", source.ID)
		}
		g := groups[id]
		if g == nil {
			g = &destination{ID: id, Project: source.Project, Task: source.Task, Provider: source.Provider, Principal: principal}
			groups[id] = g
		} else if source.Task == "" || source.Task != g.Task || source.Project != g.Project {
			return nil, fmt.Errorf("distinct threads collide at destination %s", id)
		}
		g.Sources = append(g.Sources, source)
	}
	list := make([]destination, 0, len(groups))
	for _, g := range groups {
		sort.Slice(g.Sources, func(i, j int) bool {
			a, b := g.Sources[i], g.Sources[j]
			if a.Created == b.Created {
				return a.ID < b.ID
			}
			return a.Created < b.Created
		})
		latest := g.Sources[len(g.Sources)-1]
		g.Provider = latest.Provider
		if g.Task != "" {
			g.Principal = ""
		}
		list = append(list, *g)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	return list, nil
}

func importDestination(ctx context.Context, tx *sql.Tx, d destination) error {
	// Old worker credentials and provider sessions cannot acquire this thread
	// by replaying an old request. Only a new assignment binds its execution.
	var count int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM amux_thread_events WHERE conversation_id=?", d.ID).Scan(&count); err != nil {
		return err
	}
	if count != 0 {
		return fmt.Errorf("destination %s already has new history; stop before cutover", d.ID)
	}
	var task any
	if d.Task != "" {
		task = d.Task
	}
	var project string
	var boundTask sql.NullString
	err := tx.QueryRowContext(ctx, "SELECT project_ident,task_id FROM amux_threads WHERE id=?", d.ID).Scan(&project, &boundTask)
	if errors.Is(err, sql.ErrNoRows) {
		_, err = tx.ExecContext(ctx, `INSERT INTO amux_threads(id,project_ident,task_id,provider,owner_json,created_at,principal) VALUES(?,?,?,?,?,?,?)`, d.ID, d.Project, task, d.Provider, "{}", d.Sources[0].Created, d.Principal)
	} else if err == nil && (project != d.Project || boundTask.String != d.Task) {
		return fmt.Errorf("destination %s is bound to another task/project", d.ID)
	}
	if err != nil {
		return err
	}
	for _, source := range d.Sources {
		if err := assignHistoricalAuthors(ctx, tx, source); err != nil {
			return err
		}
	}
	var total int64
	err = inImportOrder(d.Sources, func(t *legacyThread, e legacyEvent, sequence int64, id string) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO amux_thread_events(conversation_id,sequence,event_id,event_json,created_at,instance_id,author_json) VALUES(?,?,?,?,?,?,?)`, d.ID, sequence, id, string(e.Event), e.Created, e.Instance, e.Author)
		if err != nil {
			return err
		}
		total = sequence
		return nil
	})
	if err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT sequence,event_id,event_json,created_at,instance_id,author_json FROM amux_thread_events WHERE conversation_id=? ORDER BY sequence`, d.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	err = inImportOrder(d.Sources, func(_ *legacyThread, e legacyEvent, sequence int64, id string) error {
		var seq, created int64
		var storedID, payload, instance, author string
		if !rows.Next() {
			return fmt.Errorf("missing migrated entry %s/%d", d.ID, sequence)
		}
		if err := rows.Scan(&seq, &storedID, &payload, &created, &instance, &author); err != nil {
			return err
		}
		if seq != sequence || storedID != id || payload != string(e.Event) || created != e.Created || instance != e.Instance || author != e.Author {
			return fmt.Errorf("verification failed at %s/%d", d.ID, seq)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if rows.Next() {
		return fmt.Errorf("unexpected event after %s/%d", d.ID, total)
	}
	return rows.Err()
}

func assignHistoricalAuthors(ctx context.Context, tx *sql.Tx, t *legacyThread) error {
	owner := t.Owner
	authors := map[agent.Origin]string{}
	for i := len(t.Events) - 1; i >= 0; i-- {
		e := &t.Events[i]
		var event struct {
			Kind string          `json:"kind"`
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(e.Event, &event); err != nil {
			return err
		}
		current := owner
		if event.Kind == "owner_handoff" {
			var handoff struct {
				Previous agent.Origin `json:"previous_origin"`
				Current  agent.Origin `json:"current_origin"`
			}
			if err := json.Unmarshal(event.Data, &handoff); err != nil {
				return err
			}
			current = handoff.Current
			owner = handoff.Previous
		}
		if e.Instance != "" && current.InstanceID != e.Instance {
			// An old log can contain an instance without any session binding.
			// Preserve precisely what it recorded rather than assigning it to
			// the last person to work on this thread.
			current = agent.Origin{InstanceID: e.Instance, Provider: t.Provider}
		}
		if current.Provider == "" {
			current.Provider = t.Provider
		}
		if cached, ok := authors[current]; ok {
			e.Author = cached
			continue
		}
		author := agent.Attribution{Origin: current}
		if current.SessionID != "" {
			author.DisplayName = agent.DisplayName(current)
			err := tx.QueryRowContext(ctx, "SELECT agent_id FROM amux_agent_sessions WHERE project_ident=? AND session_id=?", t.Project, current.SessionID).Scan(&author.AgentID)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		raw, err := json.Marshal(author)
		if err != nil {
			return err
		}
		e.Author = string(raw)
		authors[current] = e.Author
	}
	return nil
}
