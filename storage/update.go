package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nitecon/amux/fism"
)

// Setting reads one saved value. An unset key reads as the empty string.
func (s *Store) Setting(ctx context.Context, key string) (string, error) {
	var value string
	err := s.db.QueryRowContext(ctx, "SELECT value FROM settings WHERE key=?", key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return value, err
}

// SetSetting saves one value.
func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO settings(key,value) VALUES(?,?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}

// SettingsWithPrefix returns the saved values whose keys start with prefix, in key order.
func (s *Store) SettingsWithPrefix(ctx context.Context, prefix string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT value FROM settings WHERE substr(key,1,?)=? ORDER BY key", len(prefix), prefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	values := []string{}
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			return nil, err
		}
		values = append(values, value)
	}
	return values, rows.Err()
}

// RecentRouterEvents returns the newest retained events of one type, newest first.
func (s *Store) RecentRouterEvents(ctx context.Context, id string, limit int) ([]fism.Event, error) {
	if limit < 1 || limit > 200 {
		return nil, fmt.Errorf("router event limit must be between 1 and 200")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT seq,uid,id,version,payload,source,emitted_at
	FROM router_events WHERE id=? ORDER BY seq DESC LIMIT ?`, id, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := []fism.Event{}
	for rows.Next() {
		var event fism.Event
		var payload []byte
		if err := rows.Scan(&event.Seq, &event.UID, &event.ID, &event.Version, &payload, &event.Source, &event.EmittedAt); err != nil {
			return nil, err
		}
		event.Payload = append(json.RawMessage(nil), payload...)
		events = append(events, event)
	}
	return events, rows.Err()
}

// HoldWorkerTurns stops this host from starting new prompts when none of its
// open runs has a prompt claimed or running, and reports whether the hold was
// taken. The hold lasts until ReleaseWorkerTurns or the end of the process;
// held prompts stay queued for the next process.
func (s *Store) HoldWorkerTurns(ctx context.Context) (bool, error) {
	s.turnGate.Lock()
	defer s.turnGate.Unlock()
	if s.turnsHeld {
		return true, nil
	}
	var runs []string
	s.workerRuns.Range(func(key, value any) bool {
		if _, open := value.(struct{}); open {
			runs = append(runs, key.(string))
		}
		return true
	})
	for _, run := range runs {
		var active bool
		if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM amux_thread_worker_commands
 WHERE run_id=? AND local_state IN ('claiming','started'))`, run).Scan(&active); err != nil {
			return false, err
		}
		if active {
			return false, nil
		}
	}
	s.turnsHeld = true
	return true, nil
}

// ReleaseWorkerTurns ends a hold whose restart did not happen.
func (s *Store) ReleaseWorkerTurns() {
	s.turnGate.Lock()
	defer s.turnGate.Unlock()
	s.turnsHeld = false
}
