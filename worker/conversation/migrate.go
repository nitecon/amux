package conversation

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/google/uuid"
	"github.com/nitecon/amux/worker/identity/agent"
	_ "modernc.org/sqlite"
)

// MigrateOptions selects the v0.11 sources converted into a quiesced v0.12+
// gateway database.
type MigrateOptions struct {
	Database       string   // Gateway SQLite file with the Release B schema initialized
	StandaloneMap  string   // JSON object keyed by legacy standalone conversation UUID
	AuthorMap      string   // JSON object keyed by project and legacy session UUID
	WorkerJournals []string // Quiesced Release A worker databases to check for pending delivery
	ArchiveRoots   []string // Collected device transcript directories
	Apply          bool     // Commit verified history and delete superseded sources
}

// Migrate converts v0.11 transcripts on a quiesced gateway. Without Apply it
// verifies the import and rolls it back, retaining every source.
func Migrate(ctx context.Context, opts MigrateOptions, out io.Writer) error {
	if opts.Database == "" {
		return errors.New("migration requires a gateway database")
	}
	roots := make([]string, 0, len(opts.ArchiveRoots))
	for _, root := range opts.ArchiveRoots {
		if root == "" {
			return errors.New("archive root cannot be empty")
		}
		path, err := filepath.Abs(root)
		if err != nil {
			return err
		}
		roots = append(roots, path)
	}
	if err := checkWorkerJournals(ctx, opts.WorkerJournals, out); err != nil {
		return err
	}
	return migrate(ctx, opts.Database, opts.StandaloneMap, opts.AuthorMap, roots, opts.Apply, out)
}

func migrate(ctx context.Context, database, mapping, authorMap string, roots []string, apply bool, out io.Writer) error {
	path, err := filepath.Abs(database)
	if err != nil {
		return err
	}
	u := sqliteFileURL(path)
	values := url.Values{"mode": {"rw"}, "_pragma": {"foreign_keys(1)", "busy_timeout(5000)"}, "_txlock": {"immediate"}}
	u.RawQuery = values.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, table := range []string{"amux_threads", "amux_thread_events", "amux_agents", "amux_agent_sessions"} {
		if ok, err := hasTable(ctx, tx, table); err != nil {
			return err
		} else if !ok {
			return fmt.Errorf("initialize the Release B schema before importing: missing %s", table)
		}
	}
	done, err := hasTable(ctx, tx, "v012_import_complete")
	if err != nil {
		return err
	}
	if done {
		if err = tx.Rollback(); err != nil {
			return err
		}
		fmt.Fprintln(out, "SQLite import already verified and committed.")
		if apply {
			return finishArchiveCleanup(ctx, db)
		}
		return nil
	}
	mappings := map[string]standaloneMapping{}
	if mapping != "" {
		data, err := os.ReadFile(mapping)
		if err != nil {
			return err
		}
		if err = json.Unmarshal(data, &mappings); err != nil {
			return err
		}
	}
	authors := map[string]map[string]string{}
	if authorMap != "" {
		data, err := os.ReadFile(authorMap)
		if err != nil {
			return err
		}
		if err = json.Unmarshal(data, &authors); err != nil {
			return err
		}
	}
	threads, archives, err := legacyInventory(ctx, tx, roots)
	if err != nil {
		return err
	}
	if err := includeUnsettledCommands(ctx, tx, threads); err != nil {
		return err
	}
	destinations, err := planImport(ctx, tx, threads, mappings)
	if err != nil {
		return err
	}
	total := 0
	for _, d := range destinations {
		if err := importDestination(ctx, tx, d, authors); err != nil {
			return err
		}
		for _, source := range d.Sources {
			total += len(source.Events)
		}
	}
	fmt.Fprintf(out, "Verified %d source conversations, %d destination conversations and %d entries across SQLite and %d archive files.\n", len(threads), len(destinations), total, len(archives))
	if !apply {
		fmt.Fprintln(out, "Dry run complete. Database changes rolled back and sources retained.")
		return tx.Rollback()
	}
	// Receipt and source retirement share the transaction with verified writes.
	if _, err = tx.ExecContext(ctx, `CREATE TABLE v012_import_files(path TEXT PRIMARY KEY,digest TEXT NOT NULL);
CREATE TABLE v012_import_complete(source_count INTEGER NOT NULL,destination_count INTEGER NOT NULL,event_count INTEGER NOT NULL)`); err != nil {
		return err
	}
	for _, a := range archives {
		path, err := filepath.Abs(a.Path)
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO v012_import_files(path,digest) VALUES(?,?)", path, a.Digest); err != nil {
			return err
		}
	}
	for _, table := range []string{"amux_conversation_command_changes", "amux_conversation_commands", "amux_assignment_runs", "task_revoked_conversations", "amux_fleet_conversations", "amux_conversation_events", "amux_conversations"} {
		exists, err := hasTable(ctx, tx, table)
		if err != nil {
			return err
		}
		if exists {
			if _, err := tx.ExecContext(ctx, "DELETE FROM "+table); err != nil {
				return fmt.Errorf("retire %s: %w", table, err)
			}
		}
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO v012_import_complete VALUES(?,?,?)", len(threads), len(destinations), total); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	return finishArchiveCleanup(ctx, db)
}

func hasTable(ctx context.Context, tx *sql.Tx, name string) (bool, error) {
	var exists bool
	err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name=?)", name).Scan(&exists)
	return exists, err
}

func finishArchiveCleanup(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, "SELECT path,digest FROM v012_import_files ORDER BY path")
	if err != nil {
		return err
	}
	type record struct{ path, digest string }
	var files []record
	for rows.Next() {
		var f record
		if err = rows.Scan(&f.path, &f.digest); err != nil {
			break
		}
		files = append(files, f)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return err
	}
	for _, f := range files {
		info, err := os.Lstat(f.path)
		if err == nil {
			if !info.Mode().IsRegular() {
				return fmt.Errorf("archive replaced since verification: %s", f.path)
			}
			data, err := os.ReadFile(f.path)
			if err != nil {
				return err
			}
			hash := sha256.Sum256(data)
			expected, err := hex.DecodeString(f.digest)
			if err != nil || !bytes.Equal(hash[:], expected) {
				return fmt.Errorf("archive changed since verification: %s", f.path)
			}
			if err = os.Remove(f.path); err != nil {
				return err
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if _, err = db.ExecContext(ctx, "DELETE FROM v012_import_files WHERE path=? AND digest=?", f.path, f.digest); err != nil {
			return err
		}
	}
	return nil
}

func sqliteFileURL(path string) url.URL {
	filePath := filepath.ToSlash(path)
	if !strings.HasPrefix(filePath, "/") {
		filePath = "/" + filePath
	}
	return url.URL{Scheme: "file", Path: filePath}
}

// Check device copies before opening the gateway for migration. Leave every
// outbox row intact so its originating Release A worker can deliver it.
func checkWorkerJournals(ctx context.Context, paths []string, out io.Writer) error {
	var issues []error
	for _, path := range paths {
		u := sqliteFileURL(path)
		u.RawQuery = "mode=ro"
		db, err := sql.Open("sqlite", u.String())
		if err != nil {
			issues = append(issues, fmt.Errorf("%s: %w", path, err))
			continue
		}
		var pending int
		err = db.QueryRowContext(ctx, "SELECT COUNT(*) FROM amux_worker_outbox").Scan(&pending)
		db.Close()
		if err != nil {
			issues = append(issues, fmt.Errorf("inspect Release A worker journal %s: %w", path, err))
			continue
		}
		fmt.Fprintf(out, "Worker journal %s: %d pending entries.\n", path, pending)
		if pending > 0 {
			issues = append(issues, fmt.Errorf("%s contains undelivered work: retain this journal and drain it with the matched Release A gateway and worker before import", path))
		}
	}
	return errors.Join(issues...)
}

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

func importDestination(ctx context.Context, tx *sql.Tx, d destination, authorMap map[string]map[string]string) error {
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
	if d.Task == "" {
		source := d.Sources[0]
		var hostname string
		legacyFleet, err := hasTable(ctx, tx, "amux_fleet_conversations")
		if err != nil {
			return err
		}
		if legacyFleet {
			err = tx.QueryRowContext(ctx, "SELECT hostname FROM amux_fleet_conversations WHERE conversation_id=? AND project_ident=?", source.ID, d.Project).Scan(&hostname)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO amux_fleet_threads(conversation_id,project_ident,session_id,principal,hostname) VALUES(?,?,?,?,?)", d.ID, d.Project, source.Owner.SessionID, d.Principal, hostname)
		if err != nil {
			return fmt.Errorf("index imported standalone conversation %s: %w", d.ID, err)
		}
	}
	for _, source := range d.Sources {
		if err := assignHistoricalAuthors(ctx, tx, source, authorMap[d.Project]); err != nil {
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

func assignHistoricalAuthors(ctx context.Context, tx *sql.Tx, t *legacyThread, mapping map[string]string) error {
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
			if id, supplied := mapping[current.SessionID]; supplied {
				if !validID(id) || (author.AgentID != "" && id != author.AgentID) {
					return fmt.Errorf("historical session %s conflicts with its registered identity", current.SessionID)
				}
				var matches bool
				if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM amux_agents WHERE id=? AND project_ident=? AND provider=?)", id, t.Project, current.Provider).Scan(&matches); err != nil {
					return err
				}
				if !matches {
					return fmt.Errorf("historical session %s needs a registered agent in project %s for provider %s", current.SessionID, t.Project, current.Provider)
				}
				author.AgentID = id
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
