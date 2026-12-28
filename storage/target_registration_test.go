package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nitecon/amux/auth"
	"github.com/nitecon/amux/worker/identity/agent"
)

func TestTargetRegistrationLeaseIsExplicitAndIndependentOfPresence(t *testing.T) {
	ctx := context.Background()
	s := presenceStore(t, filepath.Join(t.TempDir(), "target-registration.db"))
	if _, err := s.db.ExecContext(ctx, "UPDATE projects SET kind='adhoc' WHERE ident='presence'"); err != nil {
		t.Fatal(err)
	}
	start := time.UnixMilli(1_800_200_000_000)
	request := TargetRegistration{
		Origin: agent.Origin{
			SessionID:  "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
			InstanceID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb",
			Provider:   "codex", OS: "linux",
		},
		Generation: "cccccccc-cccc-4ccc-8ccc-cccccccccccc",
	}
	registered, err := s.RegisterTarget(ctx, "presence", request, start)
	if err != nil {
		t.Fatal(err)
	}
	if registered.SeenAt != start.UnixMilli() || registered.ExpiresAt != start.Add(120*time.Second).UnixMilli() {
		t.Fatalf("registration lease = %+v", registered)
	}

	activity := start.Add(30 * time.Second).UnixMilli()
	agent := presenceAgent(request.Origin.SessionID, request.Origin.InstanceID)
	agent.LastActivityAt = &activity
	if accepted, err := s.ReportPresence(ctx, PresenceReport{Source: "worker:target", Sequence: 1, Agents: []PresenceAgent{agent}}, start.Add(60*time.Second)); err != nil || !accepted {
		t.Fatalf("presence report accepted=%v, err=%v", accepted, err)
	}
	targets, err := s.Targets(ctx, "presence", start.Add(60*time.Second))
	if err != nil || len(targets) != 1 {
		t.Fatalf("targets=%+v, err=%v", targets, err)
	}
	if targets[0].SeenAt != registered.SeenAt || targets[0].ExpiresAt != registered.ExpiresAt {
		t.Fatalf("event activity renewed registration: before=%+v after=%+v", registered, targets[0])
	}
	if targets, err := s.Targets(ctx, "presence", start.Add(120*time.Second)); err != nil || len(targets) != 1 {
		t.Fatalf("target at exact lease boundary=%+v, err=%v", targets, err)
	}
	if targets, err := s.Targets(ctx, "presence", start.Add(120*time.Second+time.Millisecond)); err != nil || len(targets) != 0 {
		t.Fatalf("expired targets=%+v, err=%v", targets, err)
	}
}

func TestRegisterTargetRequiresProjectBinding(t *testing.T) {
	ctx := context.Background()
	s := presenceStore(t, filepath.Join(t.TempDir(), "target-binding.db"))
	remote := "github.com/example/repo"
	if _, err := s.db.ExecContext(ctx, "UPDATE projects SET canonical_remote=? WHERE ident='presence'", remote); err != nil {
		t.Fatal(err)
	}
	request := TargetRegistration{
		Origin: agent.Origin{
			SessionID:  "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
			InstanceID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb",
			Provider:   "codex", OS: "linux",
		},
		Generation: "cccccccc-cccc-4ccc-8ccc-cccccccccccc",
	}
	if _, err := s.RegisterTarget(ctx, "presence", request, time.UnixMilli(1_800_300_000_000)); !errors.Is(err, ErrTargetBinding) {
		t.Fatalf("missing canonical remote error=%v, want ErrTargetBinding", err)
	}
	request.CanonicalRemote = &remote
	if _, err := s.RegisterTarget(ctx, "presence", request, time.UnixMilli(1_800_300_000_000)); err != nil {
		t.Fatalf("matching canonical remote: %v", err)
	}
	malformed := "not a repository remote"
	request.CanonicalRemote = &malformed
	if _, err := s.RegisterTarget(ctx, "presence", request, time.UnixMilli(1_800_300_000_001)); !errors.Is(err, ErrTargetBinding) {
		t.Fatalf("malformed canonical remote error=%v, want ErrTargetBinding", err)
	}
	namespaceOnly := "github.com/example"
	request.CanonicalRemote = &namespaceOnly
	if _, err := s.RegisterTarget(ctx, "presence", request, time.UnixMilli(1_800_300_000_002)); !errors.Is(err, ErrTargetBinding) {
		t.Fatalf("remote without repository error=%v, want ErrTargetBinding", err)
	}
	var count int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM task_target_presence").Scan(&count); err != nil || count != 1 {
		t.Fatalf("failed registrations changed directory count=%d, err=%v", count, err)
	}
	request.Generation = "invalid"
	if _, err := s.RegisterTarget(ctx, "presence", request, time.UnixMilli(1_800_300_000_003)); !errors.Is(err, ErrTargetInput) {
		t.Fatalf("invalid generation error=%v, want ErrTargetInput", err)
	}
}

func TestTargetRegistrationMigrationPreservesLegacyMetadata(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "legacy-targets.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.ExecContext(ctx, `CREATE TABLE projects(ident TEXT PRIMARY KEY);
CREATE TABLE amux_go_migrations(version INTEGER PRIMARY KEY);
CREATE TABLE task_target_presence (
 project_ident TEXT NOT NULL, instance_id TEXT NOT NULL, session_id TEXT NOT NULL,
 origin_json TEXT NOT NULL, generation TEXT NOT NULL, seen_at INTEGER NOT NULL DEFAULT 0,
 canonical_remote TEXT NOT NULL DEFAULT '', display_name TEXT, hostname TEXT, advertised INTEGER NOT NULL DEFAULT 1,
 source TEXT, agent_json TEXT, report_seen_at INTEGER, output_at INTEGER, draft INTEGER NOT NULL DEFAULT 0,
 state TEXT NOT NULL DEFAULT 'unknown', identity_seq INTEGER NOT NULL DEFAULT 0, activity_seq INTEGER NOT NULL DEFAULT 0,
 PRIMARY KEY(project_ident,instance_id,session_id));
INSERT INTO task_target_presence(project_ident,instance_id,session_id,origin_json,generation,seen_at,source,agent_json,report_seen_at,output_at,draft,state,identity_seq,activity_seq,display_name,hostname)
VALUES('p','bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb','aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa','{}','cccccccc-cccc-4ccc-8ccc-cccccccccccc',10,'source','{"agent":true}',8,7,1,'busy',3,4,'Agent','host');`)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrateTargetRegistration(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var source, agentJSON, state, displayName, hostname string
	var seen, reportSeen, output, identitySeq, activitySeq int64
	var draft int
	err = db.QueryRowContext(ctx, `SELECT source,agent_json,state,display_name,hostname,seen_at,report_seen_at,output_at,draft,identity_seq,activity_seq
FROM task_target_presence WHERE project_ident='p'`).Scan(&source, &agentJSON, &state, &displayName, &hostname, &seen, &reportSeen, &output, &draft, &identitySeq, &activitySeq)
	if err != nil {
		t.Fatal(err)
	}
	if source != "source" || agentJSON != `{"agent":true}` || state != "busy" || displayName != "Agent" || hostname != "host" || seen != 10 || reportSeen != 8 || output != 7 || draft != 1 || identitySeq != 3 || activitySeq != 4 {
		t.Fatalf("migration changed legacy presence metadata")
	}
}

func TestTargetRegistrationMigrationAddsColumnsToMinimalDirectory(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "minimal-targets.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.ExecContext(ctx, `CREATE TABLE projects(ident TEXT PRIMARY KEY);
CREATE TABLE amux_go_migrations(version INTEGER PRIMARY KEY);
CREATE TABLE task_target_presence(
 project_ident TEXT NOT NULL, instance_id TEXT NOT NULL, session_id TEXT NOT NULL,
 origin_json TEXT NOT NULL, generation TEXT NOT NULL, seen_at INTEGER NOT NULL DEFAULT 0,
 hostname TEXT, PRIMARY KEY(project_ident,instance_id,session_id));
INSERT INTO task_target_presence VALUES('legacy','instance','session','{}','generation',17,'legacy-host');`); err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrateTargetRegistration(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	readTx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	columns, err := retentionTableColumns(ctx, readTx, "task_target_presence")
	_ = readTx.Rollback()
	if err != nil {
		t.Fatal(err)
	}
	for _, column := range []string{"canonical_remote", "display_name", "advertised", "source", "agent_json", "report_seen_at", "output_at", "draft", "state", "identity_seq", "activity_seq"} {
		if !columns[column] {
			t.Errorf("migration did not add %s", column)
		}
	}
	var seen int64
	var hostname string
	if err := db.QueryRowContext(ctx, "SELECT seen_at,hostname FROM task_target_presence WHERE project_ident='legacy'").Scan(&seen, &hostname); err != nil || seen != 17 || hostname != "legacy-host" {
		t.Fatalf("minimal legacy row changed: seen_at=%d hostname=%q err=%v", seen, hostname, err)
	}
}

func TestRegisterTargetRollsBackFailedInsert(t *testing.T) {
	ctx := context.Background()
	s := presenceStore(t, filepath.Join(t.TempDir(), "target-rollback.db"))
	if _, err := s.db.ExecContext(ctx, "UPDATE projects SET kind='adhoc' WHERE ident='presence'"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER reject_target_registration BEFORE INSERT ON task_target_presence
BEGIN SELECT RAISE(ABORT,'registration rejected'); END;`); err != nil {
		t.Fatal(err)
	}
	request := TargetRegistration{
		Origin:     agent.Origin{SessionID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", InstanceID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", Provider: "codex", OS: "linux"},
		Generation: "cccccccc-cccc-4ccc-8ccc-cccccccccccc",
	}
	if _, err := s.RegisterTarget(ctx, "presence", request, time.UnixMilli(1_800_400_000_000)); err == nil {
		t.Fatal("trigger-rejected registration succeeded")
	}
	var count int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM task_target_presence").Scan(&count); err != nil || count != 0 {
		t.Fatalf("failed registration left %d rows, err=%v", count, err)
	}
}

func TestTargetRegistrationUpgradePreservesFullRustDirectory(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "rust-directory.db")
	schema, err := os.ReadFile("testdata/task_status_legacy.sql")
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, string(schema)); err != nil {
		t.Fatal(err)
	}
	seedRustTaskProfile(t, ctx, db)
	original := snapshotRustSchema(t, db)
	if _, err := db.ExecContext(ctx, `INSERT INTO task_target_presence
		(project_ident,instance_id,session_id,origin_json,generation,seen_at,canonical_remote,
		display_name,hostname,advertised,source,agent_json,report_seen_at,output_at,draft,state,identity_seq,activity_seq)
		VALUES('rust-project','legacy-instance','legacy-session','{"provider":"codex"}','legacy-generation',123,'github.com/nitecon/amux',
		'Legacy agent','retained-host',1,'retained-source','{"project":"rust-project","session_id":"legacy-session"}',124,125,1,'busy',126,127)`); err != nil {
		t.Fatal(err)
	}
	var before string
	const snapshot = `SELECT json_array(project_ident,instance_id,session_id,origin_json,generation,seen_at,canonical_remote,
		display_name,hostname,advertised,source,agent_json,report_seen_at,output_at,draft,state,identity_seq,activity_seq)
		FROM task_target_presence WHERE session_id='legacy-session'`
	if err := db.QueryRowContext(ctx, snapshot).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	assertRustSchemaPreserved(t, s.db, original)
	var after string
	if err := s.db.QueryRowContext(ctx, snapshot).Scan(&after); err != nil || before != after {
		t.Fatalf("retained directory changed: before=%s after=%s error=%v", before, after, err)
	}
	assertEqual(t, s.db, "SELECT COUNT(*) FROM pragma_foreign_key_check", int64(0))
}

// Registration is permission to route manually; native reports are observations.
// Neither lease may accidentally extend or erase the other.
func TestTargetRegistrationAndNativePresenceHaveIndependentLeases(t *testing.T) {
	ctx := context.Background()
	s := presenceStore(t, filepath.Join(t.TempDir(), "directory.db"))
	if _, err := s.db.ExecContext(ctx, "UPDATE projects SET kind='adhoc',canonical_remote=NULL WHERE ident='presence'"); err != nil {
		t.Fatal(err)
	}
	now := time.UnixMilli(1_800_000_000_000)
	agent := presenceAgent("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb")
	agent.Busy = true
	if ok, err := s.ReportPresence(ctx, PresenceReport{Source: "worker:directory", Sequence: 1, Agents: []PresenceAgent{agent}}, now); err != nil || !ok {
		t.Fatalf("report: %v %v", ok, err)
	}
	if targets, err := s.Targets(ctx, "presence", now); err != nil || len(targets) != 0 {
		t.Fatalf("observation granted routing: %+v %v", targets, err)
	}
	request := TargetRegistration{Origin: agent.Origin, Generation: "cccccccc-cccc-4ccc-8ccc-cccccccccccc", Hostname: ptr("worker-host")}
	if _, err := s.RegisterTarget(ctx, "presence", request, now); err != nil {
		t.Fatal(err)
	}
	if item := onlyPresence(t, s); item.State != "busy" || item.Source != "worker:directory" {
		t.Fatalf("advertisement replaced native observation: %+v", item)
	}
	// A later advertisement can change routing metadata, never event ownership.
	request.Generation = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
	if _, err := s.RegisterTarget(ctx, "presence", request, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReportPresence(ctx, PresenceReport{Source: "worker:foreign", Sequence: 1, Agents: []PresenceAgent{agent}}, now.Add(2*time.Second)); !errors.Is(err, ErrPresenceConflict) {
		t.Fatalf("advertisement released native source ownership: %v", err)
	}
	if err := s.ReconcilePresence(ctx, now.Add(90*time.Second)); err != nil {
		t.Fatal(err)
	}
	if item := onlyPresence(t, s); item.State != "gone" {
		t.Fatalf("registration extended native liveness: %+v", item)
	}
	if targets, err := s.Targets(ctx, "presence", now.Add(90*time.Second)); err != nil || len(targets) != 1 {
		t.Fatalf("native expiry erased registration: %+v %v", targets, err)
	}
	if ok, err := s.ReportPresence(ctx, PresenceReport{Source: "worker:directory", Sequence: 2, Agents: []PresenceAgent{agent}}, now.Add(121*time.Second)); err != nil || !ok {
		t.Fatalf("fresh observation: %v %v", ok, err)
	}
	if targets, err := s.Targets(ctx, "presence", now.Add(122*time.Second)); err != nil || len(targets) != 0 {
		t.Fatalf("observation renewed manual lease: %+v %v", targets, err)
	}
	if item := onlyPresence(t, s); item.State != "busy" {
		t.Fatalf("registration expiry erased observation: %+v", item)
	}
}

func TestTargetRegistrationRebindingRevokesRoutingButKeepsDisplayHistory(t *testing.T) {
	ctx := context.Background()
	s := presenceStore(t, filepath.Join(t.TempDir(), "rebind.db"))
	remote := "github.com/example/original"
	if _, err := s.db.ExecContext(ctx, "UPDATE projects SET canonical_remote=? WHERE ident='presence'", remote); err != nil {
		t.Fatal(err)
	}
	now := time.UnixMilli(1_800_000_000_000)
	origin := presenceAgent("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb").Origin
	request := TargetRegistration{Origin: origin, Generation: "cccccccc-cccc-4ccc-8ccc-cccccccccccc", CanonicalRemote: &remote, Hostname: ptr("historical-host")}
	if _, err := s.RegisterTarget(ctx, "presence", request, now); err != nil {
		t.Fatal(err)
	}
	if targets, err := s.Targets(ctx, "presence", now); err != nil || len(targets) != 1 {
		t.Fatalf("matching target not routable: %+v %v", targets, err)
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE projects SET canonical_remote='github.com/example/replacement' WHERE ident='presence'"); err != nil {
		t.Fatal(err)
	}
	if targets, err := s.Targets(ctx, "presence", now.Add(time.Second)); err != nil || len(targets) != 0 {
		t.Fatalf("rebound target retained routing authority: %+v %v", targets, err)
	}
	// An obsolete directory entry is filtered before its legacy JSON is decoded.
	if _, err := s.db.ExecContext(ctx, "UPDATE task_target_presence SET origin_json='obsolete invalid JSON'"); err != nil {
		t.Fatal(err)
	}
	if targets, err := s.Targets(ctx, "presence", now.Add(time.Second)); err != nil || len(targets) != 0 {
		t.Fatalf("obsolete origin poisoned current directory: %+v %v", targets, err)
	}
	assertEqual(t, s.db, "SELECT hostname FROM task_target_presence WHERE session_id='aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa'", "historical-host")
	if _, err := s.RegisterTarget(ctx, "presence", request, now.Add(2*time.Second)); !errors.Is(err, ErrTargetBinding) {
		t.Fatalf("obsolete binding renewed registration: %v", err)
	}
	assertEqual(t, s.db, "SELECT seen_at FROM task_target_presence WHERE session_id='aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa'", now.UnixMilli())
}

func TestTargetDirectoryReportsMachineRankLimitAndCapacity(t *testing.T) {
	tests := []struct {
		name     string
		settings []MachineSetting
		// running is the number of tasks the machine's task agent works on.
		running  int
		checkout bool
		want     TaskMachineCapacity
	}{
		{name: "unlisted machine uses the default limit", want: TaskMachineCapacity{FreeSlots: DefaultMaxTaskAgents, Rank: 1, MaxTaskAgents: DefaultMaxTaskAgents}},
		{name: "listed machine reports limit minus running", settings: []MachineSetting{{"other", 9}, {"WORKER", 3}}, running: 1, checkout: true,
			want: TaskMachineCapacity{FreeSlots: 2, Rank: 2, MaxTaskAgents: 3, RunningTaskAgents: 1, HasCheckout: true}},
		{name: "machine at its limit stays listed with no free capacity", settings: []MachineSetting{{"worker", 1}}, running: 1,
			want: TaskMachineCapacity{FreeSlots: 0, Rank: 1, MaxTaskAgents: 1, RunningTaskAgents: 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := taskStore(t)
			ctx := context.Background()
			now := time.UnixMilli(1_800_000_000_000)
			if _, err := s.db.ExecContext(ctx, "UPDATE projects SET kind='adhoc'"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.SetMachineSettings(ctx, tt.settings); err != nil {
				t.Fatal(err)
			}
			machine := auth.WithEnrolledMachine(ctx, "11111111-1111-4111-8111-111111111111")
			host, task, chat := "worker", 1, 0
			origin, chatOrigin := machineSession(1), machineSession(2)
			if _, err := s.RegisterTarget(machine, "tasks", TargetRegistration{Origin: origin, Generation: origin.InstanceID, Slot: &task, Hostname: &host}, now); err != nil {
				t.Fatal(err)
			}
			// The chat agent of the machine is not a task target.
			if _, err := s.RegisterTarget(machine, "tasks", TargetRegistration{Origin: chatOrigin, Generation: chatOrigin.InstanceID, Slot: &chat, Chat: true, Hostname: &host}, now); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < tt.running; i++ {
				running := makeTask(t, s, nil)
				encoded, _ := json.Marshal(origin)
				if _, err := s.db.ExecContext(ctx, "UPDATE tasks SET status='in_progress',owner_agent_id=?,owner_origin_json=? WHERE id=?", origin.SessionID, string(encoded), running.ID); err != nil {
					t.Fatal(err)
				}
			}
			if tt.checkout {
				if err := s.ReportMachineCheckouts(ctx, MachineCheckoutReport{Hostname: "Worker", Checkouts: []CheckoutReportItem{{Project: "tasks"}}}, now); err != nil {
					t.Fatal(err)
				}
			}
			directory, err := s.TargetDirectory(ctx, "tasks", now)
			if err != nil || len(directory.Machines) != 1 {
				t.Fatalf("TargetDirectory machines\n Recv: %#v, %v\n Want one machine", directory.Machines, err)
			}
			got := directory.Machines[0]
			tt.want.Target, tt.want.Hostname, tt.want.OS = TaskMachineTarget{MachineID: "11111111-1111-4111-8111-111111111111", Provider: "codex"}, got.Hostname, "linux"
			if got.Hostname == nil || *got.Hostname != host || got != tt.want {
				t.Errorf("TargetDirectory machine\n Recv: %#v\n Want %#v", got, tt.want)
			}
		})
	}
}
