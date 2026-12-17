package storage

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/nitecon/amux/controllers"
	"github.com/nitecon/amux/fism"
)

func TestPresenceSummaryCountsCurrentMachinesAgentsAndOS(t *testing.T) {
	ctx := context.Background()
	s := presenceStore(t, filepath.Join(t.TempDir(), "summary.db"))
	now := time.UnixMilli(1_801_000_000_000)
	first := presenceAgent("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb")
	first.Busy = true
	firstHost := "agent-host"
	first.Hostname = &firstHost
	second := presenceAgent("cccccccc-cccc-4ccc-8ccc-cccccccccccc", "dddddddd-dddd-4ddd-8ddd-dddddddddddd")
	second.Origin.OS = "windows"
	idleSince := now.Add(-31 * time.Second).UnixMilli()
	second.LastActivityAt = &idleSince
	secondHost := "second-host"
	second.Hostname = &secondHost
	third := presenceAgent("eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee", "ffffffff-ffff-4fff-8fff-ffffffffffff")
	thirdHost := "agent-host-must-lose"
	third.Hostname = &thirdHost
	if accepted, err := s.ReportPresence(ctx, PresenceReport{Source: "native:key", Sequence: 1, OS: "linux", Hostname: summaryString("Box-A"), Agents: []PresenceAgent{first, second, third}}, now); err != nil || !accepted {
		t.Fatalf("report accepted=%v err=%v", accepted, err)
	}
	// Historical target display metadata is a hostname preference, not a lease.
	if _, err := s.db.ExecContext(ctx, `INSERT INTO task_target_presence(project_ident,instance_id,session_id,origin_json,generation,seen_at,hostname,advertised) VALUES
		(?,?,?,'{}','',1,'Target-X',0),
		('presence','other-instance',?,'{}','',2,'Same-Project',0),
		('old-project','other-instance',?,'{}','',999999,'Newest-But-Lower-Rank',0),
		('old-project','old-instance',?,'{}','',0,'Historical-Host',0)`, "presence", first.Origin.InstanceID, first.Origin.SessionID, first.Origin.SessionID, first.Origin.SessionID, second.Origin.SessionID); err != nil {
		t.Fatal(err)
	}
	// Another source aliasing the same machine differs only by hostname case.
	if accepted, err := s.ReportPresence(ctx, PresenceReport{Source: "native:peer", Sequence: 1, OS: "macos", Hostname: summaryString("BOX-A")}, now); err != nil || !accepted {
		t.Fatalf("empty report accepted=%v err=%v", accepted, err)
	}
	got, err := s.PresenceSummary(ctx, now)
	want := PresenceSummary{Machines: 3, OS: []string{"linux", "macos", "windows"}, Agents: 3, Active: 1, Idle: 1}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("summary=%+v err=%v want=%+v", got, err, want)
	}
	got, err = s.PresenceSummaryForHost(ctx, now, " TARGET-X ")
	want.ThisMachine = &MachineAgentCounts{Agents: 1, Active: 1}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("summary for local host=%+v err=%v want=%+v", got, err, want)
	}
}

func TestPresenceSummarySourceFallbackPreservesCase(t *testing.T) {
	ctx := context.Background()
	s := presenceStore(t, filepath.Join(t.TempDir(), "summary-source-case.db"))
	now := time.UnixMilli(1_801_050_000_000)
	for _, source := range []string{"Native:slot", "native:slot"} {
		if accepted, err := s.ReportPresence(ctx, PresenceReport{Source: source, Sequence: 1}, now); err != nil || !accepted {
			t.Fatalf("report %q accepted=%v err=%v", source, accepted, err)
		}
	}
	got, err := s.PresenceSummary(ctx, now)
	want := PresenceSummary{Machines: 2, OS: []string{}, Agents: 0, Active: 0}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("summary=%+v err=%v want=%+v", got, err, want)
	}
}

func TestPresenceSummaryTTLUsesMonotonicClock(t *testing.T) {
	ctx := context.Background()
	s := presenceStore(t, filepath.Join(t.TempDir(), "summary-ttl.db"))
	now := time.UnixMilli(1_801_100_000_000)
	if accepted, err := s.ReportPresence(ctx, PresenceReport{Source: "native:ttl", Sequence: 1, OS: "windows", Hostname: summaryString("Box-TTL")}, now); err != nil || !accepted {
		t.Fatalf("report accepted=%v err=%v", accepted, err)
	}
	if err := s.ReconcilePresence(ctx, now.Add(90*time.Second)); err != nil {
		t.Fatal(err)
	}
	for _, at := range []time.Time{now, now.Add(90 * time.Second)} {
		got, err := s.PresenceSummary(ctx, at)
		want := PresenceSummary{Machines: 0, OS: []string{}, Agents: 0, Active: 0}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("summary at %v = %+v, %v; want %+v", at, got, err, want)
		}
	}
}

func TestPresenceSummaryEnvelopeValidationAndRejectedReportRollback(t *testing.T) {
	ctx := context.Background()
	s := presenceStore(t, filepath.Join(t.TempDir(), "summary-rollback.db"))
	now := time.UnixMilli(1_801_200_000_000)
	for _, report := range []PresenceReport{
		{Source: "native:bad-os", Sequence: 1, OS: "plan9"},
		{Source: "native:bad-host", Sequence: 1, Hostname: summaryString("bad\nhost")},
	} {
		if accepted, err := s.ReportPresence(ctx, report, now); accepted || !errors.Is(err, ErrPresenceInput) {
			t.Fatalf("invalid envelope accepted=%v err=%v", accepted, err)
		}
	}
	badAgent := presenceAgent("eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee", "ffffffff-ffff-4fff-8fff-ffffffffffff")
	badAgent.ProjectIdent = "missing"
	if accepted, err := s.ReportPresence(ctx, PresenceReport{Source: "native:rollback", Sequence: 2, OS: "linux", Hostname: summaryString("NoCommit"), Agents: []PresenceAgent{badAgent}}, now); accepted || !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("invalid project accepted=%v err=%v", accepted, err)
	}
	assertEqual(t, s.db, "SELECT COUNT(*) FROM amux_presence_sources WHERE source='native:rollback'", int64(0))
	assertEqual(t, s.db, "SELECT COUNT(*) FROM amux_heartbeat_outbox", int64(0))
	got, err := s.PresenceSummary(ctx, now)
	want := PresenceSummary{Machines: 0, OS: []string{}, Agents: 0, Active: 0}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("summary after rollback=%+v err=%v", got, err)
	}
}

func summaryString(value string) *string { return &value }

func TestPresenceSummarySurvivesUnsubscribedHeartbeatDrainAndRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "machine-inventory.db")
	s := presenceStore(t, path)
	now := time.UnixMilli(1_800_000_000_000)
	report := PresenceReport{Source: "native:empty", Sequence: 1, OS: "linux", Hostname: ptr("Box-A")}
	if accepted, err := s.ReportPresence(ctx, report, now); err != nil || !accepted {
		t.Fatalf("empty inventory: %v %v", accepted, err)
	}
	check := func(store *Store, at time.Time, machines int, platforms []string) {
		t.Helper()
		summary, err := store.PresenceSummary(ctx, at)
		if err != nil || summary.Machines != machines || summary.Agents != 0 || summary.Active != 0 || !reflect.DeepEqual(summary.OS, platforms) {
			t.Fatalf("machine inventory: %+v error=%v want machines=%d os=%v", summary, err, machines, platforms)
		}
	}
	check(s, now, 1, []string{"linux"})
	registry, err := fism.NewRegistry([]fism.EventDefinition{controllers.ClientHeartbeatDefinition()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if drained, err := s.DrainRouterHeartbeatOutbox(ctx, registry, 200); err != nil || drained != 1 {
		t.Fatalf("drain without subscribers: %d %v", drained, err)
	}
	assertEqual(t, s.db, "SELECT COUNT(*) FROM amux_heartbeat_outbox", int64(0))
	assertEqual(t, s.db, "SELECT COUNT(*) FROM router_events", int64(0))
	check(s, now, 1, []string{"linux"})
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	check(s, now, 1, []string{"linux"})
	report.OS, report.Hostname = "windows", ptr("Box-B")
	if accepted, err := s.ReportPresence(ctx, report, now.Add(time.Millisecond)); err != nil || accepted {
		t.Fatalf("replay changed source inventory: %v %v", accepted, err)
	}
	check(s, now, 1, []string{"linux"})
	report.Sequence++
	latest := now.Add(time.Millisecond)
	if accepted, err := s.ReportPresence(ctx, report, latest); err != nil || !accepted {
		t.Fatalf("new inventory: %v %v", accepted, err)
	}
	check(s, latest, 1, []string{"windows"})
	if err := s.ReconcilePresence(ctx, latest.Add(90*time.Second)); err != nil {
		t.Fatal(err)
	}
	check(s, latest.Add(90*time.Second), 0, []string{})
	check(s, now, 0, []string{})
}

func TestPresenceSummaryUpgradePreservesAcceptedCursor(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "pre-summary.db")
	s := presenceStore(t, path)
	now := time.UnixMilli(1_800_000_000_000)
	report := PresenceReport{Source: "native:upgrade", Sequence: 7}
	if accepted, err := s.ReportPresence(ctx, report, now); err != nil || !accepted {
		t.Fatalf("seed old inventory: %v %v", accepted, err)
	}
	var uid string
	if err := s.db.QueryRowContext(ctx, "SELECT heartbeat_uid FROM amux_presence_sources WHERE source=?", report.Source).Scan(&uid); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `ALTER TABLE amux_presence_sources DROP COLUMN os;
		ALTER TABLE amux_presence_sources DROP COLUMN hostname;
		DELETE FROM amux_go_migrations WHERE version=26`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	assertEqual(t, s.db, "SELECT sequence FROM amux_presence_sources WHERE source='native:upgrade'", int64(7))
	assertEqual(t, s.db, "SELECT heartbeat_uid FROM amux_presence_sources WHERE source='native:upgrade'", uid)
	assertEqual(t, s.db, "SELECT heartbeat_seen_at FROM amux_presence_sources WHERE source='native:upgrade'", now.UnixMilli())
	assertEqual(t, s.db, "SELECT COUNT(*) FROM amux_heartbeat_outbox", int64(1))
	report.OS, report.Hostname = "windows", ptr("New-Metadata")
	if accepted, err := s.ReportPresence(ctx, report, now); err != nil || accepted {
		t.Fatalf("upgrade lost source replay fence: %v %v", accepted, err)
	}
	assertEqual(t, s.db, "SELECT COUNT(*) FROM amux_presence_sources WHERE os IS NULL AND hostname IS NULL", int64(1))
	report.Sequence++
	if accepted, err := s.ReportPresence(ctx, report, now.Add(time.Millisecond)); err != nil || !accepted {
		t.Fatalf("new inventory after upgrade: %v %v", accepted, err)
	}
	summary, err := s.PresenceSummary(ctx, now.Add(time.Millisecond))
	if err != nil || summary.Machines != 1 || !reflect.DeepEqual(summary.OS, []string{"windows"}) {
		t.Fatalf("upgraded inventory: %+v %v", summary, err)
	}
	assertEqual(t, s.db, "SELECT COUNT(*) FROM pragma_foreign_key_check", int64(0))
}
