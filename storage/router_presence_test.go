package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nitecon/amux/controllers"
	"github.com/nitecon/amux/eventbus"
	"github.com/nitecon/amux/fism"
	"github.com/nitecon/amux/worker/identity/agent"
)

func routerPresenceRegistry(t *testing.T, subscribed bool) *fism.Registry {
	t.Helper()
	events := RouterPresenceEventDefinitions()
	plugins := []fism.ControllerDefinition(nil)
	if subscribed {
		plugin := fism.ControllerDefinition{ID: "presence-consumer"}
		for _, event := range events {
			plugin.Subscriptions = append(plugin.Subscriptions, fism.Subscription{Event: event.ID, MinVersion: 1, MaxVersion: 1})
		}
		plugins = append(plugins, plugin)
	}
	registry, err := fism.NewRegistry(events, plugins)
	if err != nil {
		t.Fatal(err)
	}
	return registry
}

func presenceTick(at time.Time) fism.Event {
	return fism.Event{UID: uuid.NewString(), ID: "clock.tick", Version: 1, Payload: json.RawMessage(`{"at":1}`), Source: "clock", EmittedAt: at.UnixMilli()}
}

func readPresenceOutboxEvents(t *testing.T, s *Store, registry *fism.Registry) []fism.Event {
	t.Helper()
	if _, err := drainPresenceFixture(context.Background(), s, registry, 200); err != nil {
		t.Fatal(err)
	}
	events, err := s.RouterEvents(context.Background(), 0, 200)
	if err != nil {
		t.Fatal(err)
	}
	return events
}

func TestRouterPresenceDefinitionsAndPayloadContract(t *testing.T) {
	definitions := RouterPresenceEventDefinitions()
	want := []string{"agent.online", "agent.idle", "agent.busy", "agent.gone"}
	if len(definitions) != len(want) {
		t.Fatalf("definitions=%+v", definitions)
	}
	for i, definition := range definitions {
		if definition.ID != want[i] || definition.Version != 1 || definition.RemoteEmit {
			t.Fatalf("definition[%d]=%+v", i, definition)
		}
		if err := definition.Validate(json.RawMessage(`{"agent":{"project":"p","session_id":"s"}}`)); err != nil {
			t.Fatalf("valid payload rejected: %v", err)
		}
		for _, payload := range []string{`{}`, `{"agent":{}}`, `{"agent":{"project":null,"session_id":"s"}}`, `{"agent":{"project":"p","session_id":null}}`, `[]`} {
			if err := definition.Validate(json.RawMessage(payload)); err == nil {
				t.Fatalf("%s accepted %s", definition.ID, payload)
			}
		}
	}
}

func TestRouterPresenceOutboxTransitionsReplayAndLiveRead(t *testing.T) {
	ctx := context.Background()
	s := presenceStore(t, filepath.Join(t.TempDir(), "presence-router.db"))
	registry := routerPresenceRegistry(t, true)
	start := time.UnixMilli(1_800_400_000_000)
	agent := presenceAgent("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb")
	activity := start.UnixMilli()
	agent.LastActivityAt = &activity
	agent.AutoAssign = true
	agent.ReviewContextClear = true
	if ok, err := s.ReportPresence(ctx, PresenceReport{Source: "worker:a", Sequence: 1, Agents: []PresenceAgent{agent}}, start); err != nil || !ok {
		t.Fatalf("report accepted=%v err=%v", ok, err)
	}
	if rows := queryPresenceOutbox(t, s); len(rows) != 2 || rows[0] != "online" || rows[1] != "busy" {
		t.Fatalf("initial known-state transitions=%v", rows)
	}
	// A replay cannot create another transition.
	if ok, err := s.ReportPresence(ctx, PresenceReport{Source: "worker:a", Sequence: 1, Agents: []PresenceAgent{agent}}, start); err != nil || ok {
		t.Fatalf("replay accepted=%v err=%v", ok, err)
	}
	if _, err := drainPresenceFixture(ctx, s, registry, 1); err != nil {
		t.Fatal(err)
	}
	if n, err := drainPresenceFixture(ctx, s, registry, 200); err != nil || n != 1 {
		t.Fatalf("remaining drain=%d err=%v", n, err)
	}
	// Heartbeat-only source changes do not reannounce online; capability changes do.
	if ok, err := s.ReportPresence(ctx, PresenceReport{Source: "worker:a", Sequence: 2, Agents: []PresenceAgent{agent}}, start.Add(time.Second)); err != nil || !ok {
		t.Fatalf("heartbeat accepted=%v err=%v", ok, err)
	}
	agent.ReviewContextClear = false
	if ok, err := s.ReportPresence(ctx, PresenceReport{Source: "worker:a", Sequence: 3, Agents: []PresenceAgent{agent}}, start.Add(2*time.Second)); err != nil || !ok {
		t.Fatalf("capability report accepted=%v err=%v", ok, err)
	}
	if rows := queryPresenceOutbox(t, s); len(rows) != 1 || rows[0] != "online" {
		t.Fatalf("capability transition=%v", rows)
	}
	events := readPresenceOutboxEvents(t, s, registry)
	if len(events) != 3 || events[0].ID != "agent.online" || events[1].ID != "agent.busy" || events[2].ID != "agent.online" {
		t.Fatalf("persisted transition order=%v", eventIDs(events))
	}
	var payload struct {
		Agent map[string]any `json:"agent"`
	}
	if err := json.Unmarshal(events[2].Payload, &payload); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"project", "session_id", "instance_id", "provider", "os", "source", "busy", "draft", "auto_assign", "review_context_clear", "last_activity_at", "seen_at", "state"} {
		if _, ok := payload.Agent[key]; !ok {
			t.Errorf("event agent missing %q: %v", key, payload.Agent)
		}
	}
	if events[0].Source != "plugin:presence" || events[0].Correlation != nil {
		t.Fatalf("native source metadata=%+v", events[0])
	}

	// LivePresence is a sorted snapshot and derives TTL from the monotonic clock without changing it.
	before := readPresenceClock(t, s)
	live, err := s.LivePresence(ctx, start.Add(3*time.Second))
	if err != nil || len(live) != 1 || live[0].State != "busy" {
		t.Fatalf("live=%+v err=%v", live, err)
	}
	live, err = s.LivePresence(ctx, start.Add(200*time.Second))
	if err != nil || len(live) != 0 {
		t.Fatalf("expired live=%+v err=%v", live, err)
	}
	if after := readPresenceClock(t, s); after != before {
		t.Fatalf("LivePresence mutated clock: %d -> %d", before, after)
	}
}

func TestPresenceRoutingMetadataNormalizationReplayAndCapabilityEvents(t *testing.T) {
	ctx := context.Background()
	s := presenceStore(t, filepath.Join(t.TempDir(), "presence-routing.db"))
	start := time.UnixMilli(1_800_410_000_000)
	registry := routerPresenceRegistry(t, true)
	agent := presenceAgent("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb")
	agent.LastActivityAt = ptrI64(start.UnixMilli())
	goal, generation, agentID := "  Ship safely  ", "cccccccc-cccc-4ccc-8ccc-cccccccccccc", "  worker-17  "
	agent.Goal, agent.Generation, agent.AgentID = &goal, &generation, &agentID
	if accepted, err := s.ReportPresence(ctx, PresenceReport{Source: "worker:routing", Sequence: 4, Agents: []PresenceAgent{agent}}, start); err != nil || !accepted {
		t.Fatalf("accepted normalized routing snapshot=%v err=%v", accepted, err)
	}
	got := onlyPresence(t, s)
	if got.Goal == nil || *got.Goal != "Ship safely" || got.Generation == nil || *got.Generation != generation || got.AgentID == nil || *got.AgentID != "worker-17" {
		t.Fatalf("normalized presence routing metadata=%+v", got)
	}
	if accepted, err := s.ReportPresence(ctx, PresenceReport{Source: "worker:routing", Sequence: 4, Agents: []PresenceAgent{presenceAgent(agent.Origin.SessionID, agent.Origin.InstanceID)}}, start.Add(time.Second)); err != nil || accepted {
		t.Fatalf("replay accepted=%v err=%v", accepted, err)
	}
	if got := onlyPresence(t, s); got.Goal == nil || *got.Goal != "Ship safely" || got.Generation == nil || *got.Generation != generation || got.AgentID == nil || *got.AgentID != "worker-17" {
		t.Fatalf("replay changed stored metadata=%+v", got)
	}
	if n, err := drainPresenceFixture(ctx, s, registry, 200); err != nil || n != 2 {
		t.Fatalf("initial transitions drain=%d err=%v", n, err)
	}

	// A complete report can replace the advertised generation and invalidates
	// existing routing targets through the existing online capability event.
	newGeneration := "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
	agent.Generation = &newGeneration
	if accepted, err := s.ReportPresence(ctx, PresenceReport{Source: "worker:routing", Sequence: 5, Agents: []PresenceAgent{agent}}, start.Add(time.Second)); err != nil || !accepted {
		t.Fatalf("generation update accepted=%v err=%v", accepted, err)
	}
	if kinds := queryPresenceOutbox(t, s); len(kinds) != 1 || kinds[0] != "online" {
		t.Fatalf("generation update transitions=%v", kinds)
	}
	if n, err := drainPresenceFixture(ctx, s, registry, 200); err != nil || n != 1 {
		t.Fatalf("generation transition drain=%d err=%v", n, err)
	}
	events, err := s.RouterEvents(ctx, 0, 20)
	if err != nil || len(events) != 3 || events[2].ID != "agent.online" {
		t.Fatalf("generation update created a new event kind: ids=%v err=%v", eventIDs(events), err)
	}
	var transitioned struct {
		Agent struct {
			Goal       *string `json:"goal"`
			Generation *string `json:"generation"`
			AgentID    *string `json:"agent_id"`
		} `json:"agent"`
	}
	if err := json.Unmarshal(events[2].Payload, &transitioned); err != nil || transitioned.Agent.Goal == nil || *transitioned.Agent.Goal != "Ship safely" || transitioned.Agent.Generation == nil || *transitioned.Agent.Generation != newGeneration || transitioned.Agent.AgentID == nil || *transitioned.Agent.AgentID != "worker-17" {
		t.Fatalf("durable transition metadata=%+v err=%v", transitioned, err)
	}
	live, err := s.LivePresence(ctx, start.Add(2*time.Second))
	if err != nil || len(live) != 1 || live[0].Generation == nil || *live[0].Generation != newGeneration {
		t.Fatalf("live typed metadata=%+v err=%v", live, err)
	}
	var heartbeat []byte
	if err := s.db.QueryRowContext(ctx, "SELECT payload FROM amux_heartbeat_outbox ORDER BY id DESC LIMIT 1").Scan(&heartbeat); err != nil {
		t.Fatal(err)
	}
	var flattened struct {
		Agents []struct {
			Goal       *string `json:"goal"`
			Generation *string `json:"generation"`
			AgentID    *string `json:"agent_id"`
		} `json:"agents"`
	}
	if err := json.Unmarshal(heartbeat, &flattened); err != nil || len(flattened.Agents) != 1 || flattened.Agents[0].Generation == nil || *flattened.Agents[0].Generation != newGeneration || flattened.Agents[0].AgentID == nil || *flattened.Agents[0].AgentID != "worker-17" {
		t.Fatalf("flattened heartbeat routing metadata=%+v err=%v", flattened, err)
	}

	for name, field := range map[string]func(*PresenceAgent){
		"goal":             func(item *PresenceAgent) { bad := strings.Repeat("x", 129); item.Goal = &bad },
		"generation":       func(item *PresenceAgent) { bad := "not-a-uuid"; item.Generation = &bad },
		"agent id length":  func(item *PresenceAgent) { bad := strings.Repeat("x", 129); item.AgentID = &bad },
		"agent id control": func(item *PresenceAgent) { bad := "bad\nvalue"; item.AgentID = &bad },
	} {
		t.Run(name, func(t *testing.T) {
			invalid := presenceAgent(agent.Origin.SessionID, agent.Origin.InstanceID)
			field(&invalid)
			if accepted, err := s.ReportPresence(ctx, PresenceReport{Source: "worker:routing", Sequence: 6, Agents: []PresenceAgent{invalid}}, start.Add(2*time.Second)); accepted || !errors.Is(err, ErrPresenceInput) {
				t.Fatalf("bad routing report accepted=%v err=%v", accepted, err)
			}
		})
	}
	if accepted, err := s.ReportPresence(ctx, PresenceReport{Source: "worker:routing", Sequence: 6, Agents: []PresenceAgent{agent}}, start.Add(2*time.Second)); err != nil || !accepted {
		t.Fatalf("invalid reports advanced cursor: accepted=%v err=%v", accepted, err)
	}
}

func TestPresenceRoutingMetadataMigrationFromVersion20RetainsRowsAndCursor(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "presence-v20.db")
	s := presenceStore(t, path)
	at := time.UnixMilli(1_800_420_000_000)
	agent := presenceAgent("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb")
	if accepted, err := s.ReportPresence(ctx, PresenceReport{Source: "retained-v20", Sequence: 12, Agents: []PresenceAgent{agent}}, at); err != nil || !accepted {
		t.Fatalf("seed version-20 row accepted=%v err=%v", accepted, err)
	}
	if _, err := s.db.ExecContext(ctx, `ALTER TABLE amux_presence_agents DROP COLUMN goal;
		ALTER TABLE amux_presence_agents DROP COLUMN generation;
		ALTER TABLE amux_presence_agents DROP COLUMN agent_id;
		DELETE FROM amux_go_migrations WHERE version>=21`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("upgrade version 20 database: %v", err)
	}
	defer upgraded.Close()
	items, err := upgraded.Presence(ctx, "presence")
	if err != nil || len(items) != 1 || items[0].SeenAt != at.UnixMilli() || items[0].Goal != nil || items[0].Generation != nil || items[0].AgentID != nil {
		t.Fatalf("upgraded presence rows=%+v err=%v", items, err)
	}
	if accepted, err := upgraded.ReportPresence(ctx, PresenceReport{Source: "retained-v20", Sequence: 12, Agents: []PresenceAgent{agent}}, at.Add(time.Second)); err != nil || accepted {
		t.Fatalf("migration lost replay cursor: accepted=%v err=%v", accepted, err)
	}
	if accepted, err := upgraded.ReportPresence(ctx, PresenceReport{Source: "retained-v20", Sequence: 13, Agents: []PresenceAgent{agent}}, at.Add(time.Second)); err != nil || !accepted {
		t.Fatalf("new post-upgrade report accepted=%v err=%v", accepted, err)
	}
}

func TestRouterPresenceSourceTakeoverUnknownStaleAndOmission(t *testing.T) {
	ctx := context.Background()
	s := presenceStore(t, filepath.Join(t.TempDir(), "presence-takeover.db"))
	start := time.UnixMilli(1_800_500_000_000)
	agent := presenceAgent("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb")
	if ok, err := s.ReportPresence(ctx, PresenceReport{Source: "worker:a", Sequence: 1, Agents: []PresenceAgent{agent}}, start); err != nil || !ok {
		t.Fatalf("unknown report=%v %v", ok, err)
	}
	if rows := queryPresenceOutbox(t, s); len(rows) != 1 || rows[0] != "online" {
		t.Fatalf("unknown arrival transitions=%v", rows)
	}
	if err := s.ReconcilePresence(ctx, start.Add(90*time.Second)); err != nil {
		t.Fatal(err)
	}
	if rows := queryPresenceOutbox(t, s); len(rows) != 2 || rows[1] != "gone" {
		t.Fatalf("expiry transitions=%v", rows)
	}
	if err := s.ReconcilePresence(ctx, start.Add(180*time.Second)); err != nil {
		t.Fatal(err)
	}
	if rows := queryPresenceOutbox(t, s); len(rows) != 2 {
		t.Fatalf("gone was emitted more than once: %v", rows)
	}
	// A fresh source rejoining emits online before its known state.
	agent.LastActivityAt = ptrI64(start.UnixMilli())
	if ok, err := s.ReportPresence(ctx, PresenceReport{Source: "worker:b", Sequence: 1, Agents: []PresenceAgent{agent}}, start.Add(181*time.Second)); err != nil || !ok {
		t.Fatalf("takeover=%v %v", ok, err)
	}
	if rows := queryPresenceOutbox(t, s); len(rows) != 4 || rows[2] != "online" || rows[3] != "idle" {
		t.Fatalf("takeover transitions=%v", rows)
	}
	// A fresh but already-expired arrival must remain gone without online/gone.
	stale := presenceAgent("cccccccc-cccc-4ccc-8ccc-cccccccccccc", "dddddddd-dddd-4ddd-8ddd-dddddddddddd")
	if ok, err := s.ReportPresence(ctx, PresenceReport{Source: "worker:c", Sequence: 1, Agents: []PresenceAgent{stale}}, start.Add(-time.Second)); err != nil || !ok {
		t.Fatalf("stale report=%v %v", ok, err)
	}
	if got := queryPresenceOutbox(t, s); len(got) != 4 {
		t.Fatalf("never-live stale arrival created events: %v", got)
	}
	if ok, err := s.ReportPresence(ctx, PresenceReport{Source: "worker:b", Sequence: 2}, start.Add(182*time.Second)); err != nil || !ok {
		t.Fatalf("omission report=%v %v", ok, err)
	}
	if got := queryPresenceOutbox(t, s); len(got) != 5 || got[4] != "gone" {
		t.Fatalf("omission transitions=%v", got)
	}
}

func TestRouterPresenceUnknownBecomesKnownWithoutOnlineAndExpiredPersistedRowGoesGone(t *testing.T) {
	ctx := context.Background()
	s := presenceStore(t, filepath.Join(t.TempDir(), "presence-unknown-known.db"))
	start := time.UnixMilli(1_800_550_000_000)
	agent := presenceAgent("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb")
	if ok, err := s.ReportPresence(ctx, PresenceReport{Source: "worker:a", Sequence: 1, Agents: []PresenceAgent{agent}}, start); err != nil || !ok {
		t.Fatalf("unknown report=%v %v", ok, err)
	}
	agent.LastActivityAt = ptrI64(start.UnixMilli())
	if ok, err := s.ReportPresence(ctx, PresenceReport{Source: "worker:a", Sequence: 2, Agents: []PresenceAgent{agent}}, start.Add(time.Second)); err != nil || !ok {
		t.Fatalf("known report=%v %v", ok, err)
	}
	if got := queryPresenceOutbox(t, s); len(got) != 2 || got[0] != "online" || got[1] != "busy" {
		t.Fatalf("unknown-to-known transitions=%v", got)
	}

	// Advance the global clock via a different current report without reconciling the first row.
	other := presenceAgent("cccccccc-cccc-4ccc-8ccc-cccccccccccc", "dddddddd-dddd-4ddd-8ddd-dddddddddddd")
	other.LastActivityAt = ptrI64(start.Add(91 * time.Second).UnixMilli())
	if ok, err := s.ReportPresence(ctx, PresenceReport{Source: "worker:b", Sequence: 1, Agents: []PresenceAgent{other}}, start.Add(91*time.Second)); err != nil || !ok {
		t.Fatalf("clock advance report=%v %v", ok, err)
	}
	if err := s.ReconcilePresence(ctx, start.Add(91*time.Second)); err != nil {
		t.Fatal(err)
	}
	var oldState string
	if err := s.db.QueryRowContext(ctx, "SELECT state FROM amux_presence_agents WHERE session_id=?", agent.Origin.SessionID).Scan(&oldState); err != nil || oldState != "gone" {
		t.Fatalf("expired persisted state=%q err=%v", oldState, err)
	}
	got := queryPresenceOutbox(t, s)
	if len(got) != 5 || got[4] != "gone" {
		t.Fatalf("expired persisted transitions=%v", got)
	}
}

func TestRouterPresenceTickCausalityAndRollback(t *testing.T) {
	ctx := context.Background()
	s := presenceStore(t, filepath.Join(t.TempDir(), "presence-tick.db"))
	registry := routerPresenceRegistry(t, true)
	start := time.UnixMilli(1_800_600_000_000)
	agent := presenceAgent("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb")
	activity := start.UnixMilli()
	agent.LastActivityAt = &activity
	if ok, err := s.ReportPresence(ctx, PresenceReport{Source: "worker:a", Sequence: 1, Agents: []PresenceAgent{agent}}, start); err != nil || !ok {
		t.Fatalf("report=%v %v", ok, err)
	}
	if n, err := drainPresenceFixture(ctx, s, registry, 200); err != nil || n != 2 {
		t.Fatalf("native transition drain=%d err=%v", n, err)
	}
	changes := s.EventBus().Subscribe(4)
	defer changes.Unsubscribe()
	clock := presenceTick(start.Add(30 * time.Second))
	if err := s.ReconcileRouterPresence(ctx, registry, clock); err != nil {
		t.Fatal(err)
	}
	seenRouterChanged, seenPresenceChanged := false, false
	for i := 0; i < 2; i++ {
		select {
		case change := <-changes.C:
			seenRouterChanged = seenRouterChanged || change.Topic == eventbus.RouterChanged
			seenPresenceChanged = seenPresenceChanged || change.Topic == eventbus.PresenceChanged
		case <-time.After(time.Second):
			t.Fatal("clock reconciliation did not publish both committed change notifications")
		}
	}
	if !seenRouterChanged || !seenPresenceChanged {
		t.Fatalf("committed notifications router=%v presence=%v", seenRouterChanged, seenPresenceChanged)
	}
	events, err := s.RouterEvents(ctx, 0, 20)
	if err != nil || len(events) != 3 || events[2].ID != "agent.idle" {
		t.Fatalf("tick events=%v err=%v", eventIDs(events), err)
	}
	if events[2].Source != "plugin:presence" || events[2].Correlation == nil || *events[2].Correlation != clock.UID {
		t.Fatalf("tick event causality=%+v", events[2])
	}
	if err := s.db.QueryRowContext(ctx, "SELECT observed_at FROM amux_presence_clock WHERE id=1").Scan(new(int64)); err != nil {
		t.Fatal(err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := pruneRouterRetentionIn(ctx, tx, time.Now().Add(time.Hour).UnixMilli(), nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	remaining, err := s.RouterEvents(ctx, 0, 20)
	if err != nil || len(remaining) != 1 || remaining[0].Seq != events[2].Seq {
		t.Fatalf("retention removed an unsettled presence broadcast: %+v %v", remaining, err)
	}

	// An invalid clock-tick event still advances/evaluates atomically only when all outputs can persist.
	rollbackStore := presenceStore(t, filepath.Join(t.TempDir(), "presence-rollback.db"))
	if ok, err := rollbackStore.ReportPresence(ctx, PresenceReport{Source: "worker:a", Sequence: 1, Agents: []PresenceAgent{agent}}, start); err != nil || !ok {
		t.Fatalf("rollback fixture report=%v %v", ok, err)
	}
	if _, err := rollbackStore.db.ExecContext(ctx, `CREATE TRIGGER fail_presence_idle BEFORE INSERT ON router_events WHEN NEW.id='agent.idle' BEGIN SELECT RAISE(ABORT,'injected'); END`); err != nil {
		t.Fatal(err)
	}
	failedTick := presenceTick(start.Add(30 * time.Second))
	if err := rollbackStore.ReconcileRouterPresence(ctx, registry, failedTick); err == nil {
		t.Fatal("tick unexpectedly succeeded after injected event insert failure")
	}
	if got := onlyPresence(t, rollbackStore).State; got != "busy" {
		t.Fatalf("failed tick changed state to %q", got)
	}
	if pending := queryPresenceOutbox(t, rollbackStore); len(pending) != 2 {
		t.Fatalf("failed tick did not retain causal events: %v", pending)
	}
}

func TestRouterPresenceOutboxAckRollbackAndUnsubscribedDrain(t *testing.T) {
	ctx := context.Background()
	s := presenceStore(t, filepath.Join(t.TempDir(), "presence-ack.db"))
	start := time.UnixMilli(1_800_700_000_000)
	agent := presenceAgent("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb")
	agent.LastActivityAt = ptrI64(start.UnixMilli())
	if ok, err := s.ReportPresence(ctx, PresenceReport{Source: "worker:a", Sequence: 1, Agents: []PresenceAgent{agent}}, start); err != nil || !ok {
		t.Fatalf("report=%v %v", ok, err)
	}
	if n, err := drainPresenceFixture(ctx, s, routerPresenceRegistry(t, false), 200); err != nil || n != 2 {
		t.Fatalf("unsubscribed drain=%d err=%v", n, err)
	}
	if count := countRouterEvents(t, s); count != 0 {
		t.Fatalf("unsubscribed events persisted=%d", count)
	}
	if pending := queryPresenceOutbox(t, s); len(pending) != 0 {
		t.Fatalf("unsubscribed rows not acknowledged: %v", pending)
	}

	rollbackStore := presenceStore(t, filepath.Join(t.TempDir(), "presence-ack-rollback.db"))
	if ok, err := rollbackStore.ReportPresence(ctx, PresenceReport{Source: "worker:a", Sequence: 1, Agents: []PresenceAgent{agent}}, start); err != nil || !ok {
		t.Fatalf("rollback fixture=%v %v", ok, err)
	}
	if _, err := rollbackStore.db.ExecContext(ctx, `CREATE TRIGGER fail_presence_publication BEFORE INSERT ON router_events BEGIN SELECT RAISE(ABORT,'injected'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := drainPresenceFixture(ctx, rollbackStore, routerPresenceRegistry(t, true), 200); err == nil {
		t.Fatal("drain unexpectedly succeeded after injected publication failure")
	}
	if pending := queryPresenceOutbox(t, rollbackStore); len(pending) != 2 || countRouterEvents(t, rollbackStore) != 0 {
		t.Fatalf("failed ack did not rollback events/outbox: pending=%v", pending)
	}
}

func queryPresenceOutbox(t *testing.T, s *Store) []string {
	t.Helper()
	rows, err := s.db.QueryContext(context.Background(), "SELECT kind FROM amux_presence_outbox ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var kinds []string
	for rows.Next() {
		var kind string
		if err := rows.Scan(&kind); err != nil {
			t.Fatal(err)
		}
		kinds = append(kinds, kind)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return kinds
}

func readPresenceClock(t *testing.T, s *Store) int64 {
	t.Helper()
	var value int64
	if err := s.db.QueryRowContext(context.Background(), "SELECT observed_at FROM amux_presence_clock WHERE id=1").Scan(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

func countRouterEvents(t *testing.T, s *Store) int {
	t.Helper()
	var count int
	if err := s.db.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM router_events").Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func eventIDs(events []fism.Event) []string {
	ids := make([]string, len(events))
	for i, event := range events {
		ids[i] = event.ID
	}
	return ids
}

func ptrI64(value int64) *int64 { return &value }

func emitObservationFixtureEvent(t *testing.T, s *Store, registry *fism.Registry, id, source, payload string, at int64) fism.Event {
	t.Helper()
	result, err := s.EmitRouterEvent(context.Background(), registry, fism.EmitRequest{ID: id, Version: 1, Source: source, Payload: json.RawMessage(payload)})
	if err != nil || !result.Stored {
		t.Fatalf("persist %s: %+v %v", id, result, err)
	}
	// These are durable replay events from an earlier server time. The runtime
	// still reads the authoritative journal record rather than a forged callback.
	if _, err := s.db.Exec("UPDATE router_events SET emitted_at=? WHERE seq=?", at, result.Event.Seq); err != nil {
		t.Fatal(err)
	}
	result.Event.EmittedAt = at
	return result.Event
}

func TestPresenceObservationRuntimePreservesCausalityAndIndependentLeases(t *testing.T) {
	ctx := context.Background()
	s := presenceStore(t, filepath.Join(t.TempDir(), "observations.db"))
	if _, err := s.db.Exec("UPDATE projects SET kind='adhoc' WHERE ident='presence'"); err != nil {
		t.Fatal(err)
	}
	origin := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "codex", OS: "linux"}
	base := time.Now().Add(-91 * time.Second).UnixMilli()
	if _, err := s.RegisterTarget(ctx, "presence", TargetRegistration{Origin: origin, Generation: uuid.NewString(), Hostname: ptr("retained-host")}, time.UnixMilli(base)); err != nil {
		t.Fatal(err)
	}
	task, err := s.InsertTask(ctx, TaskInsert{Project: "presence", Title: "Must stay queued", Reporter: "fixture"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("UPDATE tasks SET created_at=?,updated_at=? WHERE id=?", base-1, base-1, task.ID); err != nil {
		t.Fatal(err)
	}
	runtime, err := fism.NewRuntime(s, s.EventBus(), nativePresenceDefinitions(), []fism.Controller{controllers.PresenceController(s), nativePresenceObserver()}, fism.RunConfig{Capacity: 1})
	if err != nil {
		t.Fatal(err)
	}
	heartbeatPayload := `{"os":"linux","hostname":"retained-host","agents":[{"project":"presence","session_id":"` + origin.SessionID + `","instance_id":"` + origin.InstanceID + `","provider":"codex","os":"linux","canonical_remote":"  ","auto_assign":true,"source":"forged","rank":9007199254740993}]}`
	heartbeat := emitObservationFixtureEvent(t, s, runtime.Registry(), controllers.ClientHeartbeatID, "legacy:runtime", heartbeatPayload, base)
	activity := emitObservationFixtureEvent(t, s, runtime.Registry(), controllers.ClientActivityID, "legacy:runtime", `{"session_id":"`+origin.SessionID+`","instance_id":"`+origin.InstanceID+`","output_at":`+strconv.FormatInt(base-31_000, 10)+`,"draft":false}`, base+1)
	stop := runRouterFixture(t, runtime)
	defer stop()
	waitRouterDeliveryState(t, s, heartbeat.Seq, "presence", "completed")
	waitRouterDeliveryState(t, s, activity.Seq, "presence", "completed")
	idle := awaitSourceEvent(t, s, "agent.idle")
	if idle.Source != "plugin:presence" || idle.Correlation == nil || *idle.Correlation != activity.UID {
		t.Fatalf("activity lost its cause: %+v", idle)
	}
	if !strings.Contains(string(idle.Payload), "9007199254740993") || !strings.Contains(string(idle.Payload), `"source":"legacy:runtime"`) {
		t.Fatalf("observation snapshot lost fields or source authority: %s", idle.Payload)
	}
	live, err := s.LivePresence(ctx, time.UnixMilli(base+31_001))
	if err != nil || len(live) != 1 || live[0].State != "idle" || live[0].AutoAssign || live[0].ReviewContextClear {
		t.Fatalf("raw observation gained native execution capabilities: %+v %v", live, err)
	}
	if err := s.ReconcileAssignments(ctx, time.UnixMilli(base+31_001)); err != nil {
		t.Fatal(err)
	}
	detail, err := s.Task(ctx, "presence", task.ID)
	if err != nil || detail.Task.Status != "todo" || detail.Task.OwnerOrigin != nil {
		t.Fatalf("raw observation claimed queued work: %+v %v", detail, err)
	}
	tick := emitObservationFixtureEvent(t, s, runtime.Registry(), "clock.tick", "clock", `{}`, base+91_000)
	waitRouterDeliveryState(t, s, tick.Seq, "presence", "completed")
	gone := awaitSourceEvent(t, s, "agent.gone")
	if gone.Correlation == nil || *gone.Correlation != tick.UID {
		t.Fatalf("expiry lost its clock cause: %+v", gone)
	}
	if targets, err := s.Targets(ctx, "presence", time.UnixMilli(base+91_000)); err != nil || len(targets) != 1 {
		t.Fatalf("event expiry erased independent routing lease: %+v %v", targets, err)
	}
	if err := s.ReconcileRouterPresence(ctx, runtime.Registry(), heartbeat); err != nil {
		t.Fatal(err)
	}
	if live, err := s.LivePresence(ctx, time.UnixMilli(base+91_000)); err != nil || len(live) != 0 {
		t.Fatalf("replay resurrected expired observation: %+v %v", live, err)
	}
	assertEqual(t, s.db, "SELECT COUNT(*) FROM pragma_foreign_key_check", int64(0))
}

func TestPresenceBindingFilterKeepsEmptySnapshotClock(t *testing.T) {
	ctx := context.Background()
	s := presenceStore(t, filepath.Join(t.TempDir(), "filtered-clock.db"))
	base := time.Now().UnixMilli()
	if _, err := s.db.Exec("UPDATE projects SET canonical_remote='github.com/example/new' WHERE ident='presence'"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("UPDATE amux_presence_clock SET observed_at=? WHERE id=1", base+91_000); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO rawpresence_sources(source,heartbeat_seq,heartbeat_uid,heartbeat_seen_at,os,hostname)
		VALUES('raw:clock',1,?,?,'linux','Expired-Machine')`, uuid.NewString(), base); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO amux_presence_agents(project_ident,instance_id,session_id,provider,os,source,sequence,seen_at,
		last_activity_at,busy,draft,auto_assign,review_context_clear,state,report_kind,event_agent_json,binding_required,binding_remote)
		VALUES('presence','instance','session','codex','linux','raw:clock',1,?, ?,0,0,0,0,'idle','event',
		'{"project":"presence","instance_id":"instance","session_id":"session","provider":"codex","os":"linux"}',1,'github.com/example/old')`,
		base+90_000, base+50_000); err != nil {
		t.Fatal(err)
	}
	live, observed, err := livePresenceSnapshot(ctx, s.db, base+1)
	if err != nil || len(live) != 0 || observed != base+91_000 {
		t.Fatalf("all-hidden snapshot lost clock: live=%+v observed=%d error=%v", live, observed, err)
	}
	summary, err := s.PresenceSummary(ctx, time.UnixMilli(base+1))
	if err != nil || summary.Machines != 0 || summary.Agents != 0 {
		t.Fatalf("binding filter resurrected expired inventory: %+v %v", summary, err)
	}
}

func TestPresenceObservationFanoutFailureRollsBackCursorClockAndRows(t *testing.T) {
	ctx := context.Background()
	s := presenceStore(t, filepath.Join(t.TempDir(), "observation-rollback.db"))
	registry, err := fism.NewRegistry(nativePresenceDefinitions(), []fism.ControllerDefinition{controllers.PresenceController(nil).Definition, nativePresenceObserver().Definition})
	if err != nil {
		t.Fatal(err)
	}
	root := emitObservationFixtureEvent(t, s, registry, controllers.ClientHeartbeatID, "raw:atomic", `{"agents":[
		{"project":"unregistered","instance_id":"one","session_id":"first","provider":"legacy","os":"linux"},
		{"project":"","instance_id":"two","session_id":"second","provider":"legacy","os":"windows"}]}`, time.Now().UnixMilli())
	if _, err := s.db.Exec(`CREATE TRIGGER fail_second_presence_event BEFORE INSERT ON router_events
		WHEN NEW.id='agent.online' AND json_extract(NEW.payload,'$.agent.session_id')='second'
		BEGIN SELECT RAISE(ABORT,'fixture second observation failed'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.ReconcileRouterPresence(ctx, registry, root); err == nil {
		t.Fatal("partial fanout failure was swallowed")
	}
	assertEqual(t, s.db, "SELECT COUNT(*) FROM amux_presence_agents", int64(0))
	assertEqual(t, s.db, "SELECT COUNT(*) FROM rawpresence_sources", int64(0))
	assertEqual(t, s.db, "SELECT observed_at FROM amux_presence_clock WHERE id=1", int64(0))
	assertEqual(t, s.db, "SELECT COUNT(*) FROM amux_presence_outbox", int64(0))
	assertEqual(t, s.db, "SELECT COUNT(*) FROM router_events", int64(1))
	assertEqual(t, s.db, "SELECT COUNT(*) FROM router_deliveries WHERE plugin='observer'", int64(0))
	if _, err := s.db.Exec("DROP TRIGGER fail_second_presence_event"); err != nil {
		t.Fatal(err)
	}
	if err := s.ReconcileRouterPresence(ctx, registry, root); err != nil {
		t.Fatal(err)
	}
	if err := s.ReconcileRouterPresence(ctx, registry, root); err != nil {
		t.Fatal(err)
	}
	assertEqual(t, s.db, "SELECT COUNT(*) FROM amux_presence_agents WHERE report_kind='event' AND auto_assign=0", int64(2))
	assertEqual(t, s.db, "SELECT heartbeat_seq FROM rawpresence_sources WHERE source='raw:atomic'", root.Seq)
	assertEqual(t, s.db, "SELECT observed_at FROM amux_presence_clock WHERE id=1", root.EmittedAt)
	assertEqual(t, s.db, "SELECT COUNT(*) FROM router_events WHERE id='agent.online'", int64(2))
	assertEqual(t, s.db, "SELECT COUNT(*) FROM projects WHERE ident='unregistered' OR ident=''", int64(0))
}

func TestPresenceObservationFullRustProfileKeepsArchivesAndSeparateCursors(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "rust-observations.db")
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
	if _, err := db.ExecContext(ctx, `INSERT INTO presence_clock(id,observed_at) VALUES(1,1000);
		INSERT INTO presence_sources(source,heartbeat_seq) VALUES('rust-source',77);
		INSERT INTO router_events(seq,uid,id,version,payload,source,emitted_at)
		VALUES(77,'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa','client.heartbeat',1,
		'{"os":"windows","hostname":"Archive-Host","agents":[]}','rust-source',1000);
		INSERT INTO task_target_presence(project_ident,instance_id,session_id,origin_json,generation,seen_at,hostname,
		advertised,source,agent_json,report_seen_at,output_at,state,identity_seq,activity_seq)
		VALUES('rust-project','legacy-instance','legacy-session','{"provider":"codex"}','legacy-generation',1000,'Manual-Host',1,
		'rust-source','{"project":"rust-project","instance_id":"legacy-instance","session_id":"legacy-session","provider":"codex","os":"windows","opaque":9007199254740993}',1000,900,'idle',77,78);`); err != nil {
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
	assertEqual(t, s.db, "SELECT source FROM amux_presence_agents WHERE session_id='legacy-session'", "rust-source")
	assertEqual(t, s.db, "SELECT report_kind FROM amux_presence_agents WHERE session_id='legacy-session'", "event")
	assertEqual(t, s.db, "SELECT activity_seq FROM amux_presence_agents WHERE session_id='legacy-session'", int64(78))
	assertEqual(t, s.db, "SELECT COUNT(*) FROM amux_presence_sources WHERE source='rust-source'", int64(0))
	assertEqual(t, s.db, "SELECT heartbeat_seq FROM rawpresence_sources WHERE source='rust-source'", int64(77))
	// The native local sequence starts at one even when the imported global
	// router sequence for the same source is much larger.
	origin := agent.Origin{SessionID: uuid.NewString(), InstanceID: uuid.NewString(), Provider: "codex", OS: "linux"}
	if accepted, err := s.ReportPresence(ctx, PresenceReport{Source: "rust-source", Sequence: 1, Agents: []PresenceAgent{{ProjectIdent: "rust-project", Origin: origin}}}, time.Now()); err != nil || !accepted {
		t.Fatalf("raw global cursor blocked native local sequence: %v %v", accepted, err)
	}
	assertEqual(t, s.db, "SELECT sequence FROM amux_presence_sources WHERE source='rust-source'", int64(1))
	assertEqual(t, s.db, "SELECT heartbeat_seq FROM rawpresence_sources WHERE source='rust-source'", int64(77))
	assertEqual(t, s.db, "SELECT state FROM amux_presence_agents WHERE session_id='legacy-session'", "gone")
	assertEqual(t, s.db, "SELECT report_seen_at FROM task_target_presence WHERE session_id='legacy-session'", int64(1000))
	assertEqual(t, s.db, "SELECT output_at FROM task_target_presence WHERE session_id='legacy-session'", int64(900))
	assertEqual(t, s.db, "SELECT activity_seq FROM task_target_presence WHERE session_id='legacy-session'", int64(78))
	assertEqual(t, s.db, "SELECT hostname FROM task_target_presence WHERE session_id='legacy-session'", "Manual-Host")
	assertEqual(t, s.db, "SELECT heartbeat_seq FROM presence_sources WHERE source='rust-source'", int64(77))
	assertEqual(t, s.db, "SELECT observed_at FROM presence_clock WHERE id=1", int64(1000))
	assertEqual(t, s.db, "SELECT COUNT(*) FROM task_reviews WHERE source_task_id='rust-source'", int64(1))
	assertEqual(t, s.db, "SELECT COUNT(*) FROM pragma_foreign_key_check", int64(0))
}

func TestPresenceObservationSummaryMatchesLegacyInventoryContract(t *testing.T) {
	ctx := context.Background()
	s := presenceStore(t, filepath.Join(t.TempDir(), "legacy-summary.db"))
	registry, err := fism.NewRegistry(nativePresenceDefinitions(), []fism.ControllerDefinition{controllers.PresenceController(nil).Definition, nativePresenceObserver().Definition})
	if err != nil {
		t.Fatal(err)
	}
	base := time.Now().UnixMilli()
	emit := func(id, source, payload string) {
		t.Helper()
		root := emitObservationFixtureEvent(t, s, registry, id, source, payload, base)
		if err := s.ReconcileRouterPresence(ctx, registry, root); err != nil {
			t.Fatal(err)
		}
	}
	linux := `{"project":"p","session_id":"linux-agent","instance_id":"instance","provider":"codex","os":"linux"}`
	unresolved := `{"project":"","session_id":"unresolved-agent","instance_id":"instance","provider":"codex","os":"linux"}`
	windows := `{"project":"p","session_id":"windows-agent","instance_id":"instance","provider":"claude","os":"windows"}`
	emit(controllers.ClientHeartbeatID, "client:linux", `{"os":"linux","agents":[`+linux+`,`+linux+`,`+unresolved+`]}`)
	emit(controllers.ClientHeartbeatID, "client:windows-one", `{"agents":[`+windows+`]}`)
	emit(controllers.ClientHeartbeatID, "client:windows-two", `{"os":"windows","agents":[]}`)
	emit(controllers.LegacyActivityID, "client:linux", `{"session_id":"linux-agent","instance_id":"instance","output_at":`+strconv.FormatInt(base, 10)+`,"draft":false}`)
	check := func(machines int, platforms []string) {
		t.Helper()
		summary, err := s.PresenceSummary(ctx, time.UnixMilli(base+10))
		if err != nil || summary.Machines != machines || summary.Agents != 3 || summary.Active != 1 || strings.Join(summary.OS, ",") != strings.Join(platforms, ",") {
			t.Fatalf("legacy inventory: %+v error=%v", summary, err)
		}
	}
	check(3, []string{"linux", "windows"})
	emit(controllers.ClientHeartbeatID, "client:windows-two", `{"os":"windows","agents":[]}`)
	check(3, []string{"linux", "windows"})
	emit(controllers.ClientHeartbeatID, "client:mac", `{"os":"macos","agents":[]}`)
	check(4, []string{"linux", "macos", "windows"})
	if _, err := s.db.Exec("UPDATE rawpresence_sources SET heartbeat_seen_at=? WHERE source='client:windows-two'", base-presenceGoneAfter); err != nil {
		t.Fatal(err)
	}
	check(3, []string{"linux", "macos", "windows"})
	assertEqual(t, s.db, "SELECT COUNT(*) FROM projects WHERE ident='p' OR ident=''", int64(0))
}

func TestPresenceObservationExtraHostIsNotRegisteredMetadata(t *testing.T) {
	ctx := context.Background()
	s := presenceStore(t, filepath.Join(t.TempDir(), "opaque-host.db"))
	registry, err := fism.NewRegistry(nativePresenceDefinitions(), []fism.ControllerDefinition{controllers.PresenceController(nil).Definition, nativePresenceObserver().Definition})
	if err != nil {
		t.Fatal(err)
	}
	root := emitObservationFixtureEvent(t, s, registry, controllers.ClientHeartbeatID, "raw:host", `{"agents":[
		{"project":"presence","instance_id":"instance","session_id":"session","provider":"codex","os":"linux",
		"name":"Agent label","hostname":"Unregistered-Extra"}]}`, time.Now().UnixMilli())
	if err := s.ReconcileRouterPresence(ctx, registry, root); err != nil {
		t.Fatal(err)
	}
	assertEqual(t, s.db, "SELECT COUNT(*) FROM amux_presence_agents WHERE hostname IS NULL", int64(1))
	assertEqual(t, s.db, "SELECT json_extract(event_agent_json,'$.hostname') FROM amux_presence_agents", "Unregistered-Extra")
	host, err := registeredNotificationHost(ctx, s.db, "presence", json.RawMessage(`{"session_id":"session","instance_id":"instance"}`))
	if err != nil || host != nil {
		t.Fatalf("opaque event field became registered host provenance: %v %v", host, err)
	}
	summary, err := s.PresenceSummary(ctx, time.Now())
	if err != nil || summary.Machines != 1 || summary.Agents != 1 {
		t.Fatalf("opaque event metadata created a second machine: %+v %v", summary, err)
	}
}

func nativePresenceDefinitions() []fism.EventDefinition {
	return append(append(RouterPresenceEventDefinitions(), controllers.ClockDefinition(), controllers.ClientHeartbeatDefinition()), controllers.ActivityEventDefinitions()...)
}
func nativePresenceObserver() fism.Controller {
	subscriptions := make([]fism.Subscription, 0, 4)
	for _, id := range []string{"agent.online", "agent.busy", "agent.idle", "agent.gone"} {
		subscriptions = append(subscriptions, fism.Subscription{Event: id, MinVersion: 1, MaxVersion: 1})
	}
	return fism.Controller{Definition: fism.ControllerDefinition{ID: "observer", Subscriptions: subscriptions}}
}
func nativePresenceRegistry(t *testing.T) *fism.Registry {
	t.Helper()
	r, err := fism.NewRegistry(nativePresenceDefinitions(), []fism.ControllerDefinition{nativePresenceObserver().Definition})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestPresencePluginClockTransitionIsCausalAndDoesNotRunAssignment(t *testing.T) {
	s := presenceStore(t, filepath.Join(t.TempDir(), "presence-plugin.db"))
	ctx := context.Background()
	runtime, err := fism.NewRuntime(s, s.EventBus(), nativePresenceDefinitions(), []fism.Controller{controllers.PresenceController(s), nativePresenceObserver()}, fism.RunConfig{Capacity: 4})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	reportedAt := now.Add(-31 * time.Second)
	activity := reportedAt.UnixMilli()
	agent := presenceAgent("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb")
	agent.LastActivityAt = &activity
	agent.AutoAssign = true
	agent.ReviewContextClear = true
	if ok, err := s.ReportPresence(ctx, PresenceReport{Source: "worker:presence", Sequence: 1, Agents: []PresenceAgent{agent}}, reportedAt); err != nil || !ok {
		t.Fatalf("report %v %v", ok, err)
	}
	queued, err := s.InsertTask(ctx, TaskInsert{Project: "presence", Title: "Must remain queued", Reporter: "fixture"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	stopSource := runOwnedRouterFixture(t, func(ctx context.Context) error {
		return controllers.RunPresenceSource(ctx, presenceSourceFixture{Store: s, runtime: runtime}, runtime.Registry(), s.EventBus())
	})
	stopRuntime := runRouterFixture(t, runtime)
	online := awaitSourceEvent(t, s, "agent.online")
	busy := awaitSourceEvent(t, s, "agent.busy")
	if online.Correlation != nil || busy.Correlation != nil {
		t.Fatalf("native report incorrectly borrowed clock cause: online=%+v busy=%+v", online, busy)
	}
	clock, err := s.EmitRouterEvent(ctx, runtime.Registry(), fism.EmitRequest{ID: "clock.tick", Version: 1, Source: "clock", Payload: []byte(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	idle := awaitSourceEvent(t, s, "agent.idle")
	if idle.Source != "plugin:presence" || idle.Correlation == nil || *idle.Correlation != clock.Event.UID {
		t.Fatalf("idle causality %+v", idle)
	}
	var payload struct {
		Agent struct {
			Project     string `json:"project"`
			SessionID   string `json:"session_id"`
			Source      string `json:"source"`
			AutoAssign  bool   `json:"auto_assign"`
			ReviewClear bool   `json:"review_context_clear"`
		} `json:"agent"`
	}
	if err := json.Unmarshal(idle.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Agent.Project != "presence" || payload.Agent.SessionID != agent.Origin.SessionID || payload.Agent.Source != "worker:presence" || !payload.Agent.AutoAssign || !payload.Agent.ReviewClear {
		t.Fatalf("native capability snapshot %+v", payload)
	}
	waitRouterDeliveryState(t, s, clock.Event.Seq, "presence", "completed")
	live, err := s.LivePresence(ctx, time.Now())
	if err != nil || len(live) != 1 || live[0].State != "idle" {
		t.Fatalf("authoritative live snapshot %+v %v", live, err)
	}
	var owner *string
	if err := s.db.QueryRow("SELECT owner_agent_id FROM tasks WHERE id=?", queued.ID).Scan(&owner); err != nil || owner != nil {
		t.Fatalf("presence plugin invoked assignment owner=%v err=%v", owner, err)
	}
	stopSource()
	stopRuntime()
}

func TestPresenceTransitionFailureRollsBackStateClockAndReportCursor(t *testing.T) {
	s := presenceStore(t, filepath.Join(t.TempDir(), "presence-rollback.db"))
	ctx := context.Background()
	r := nativePresenceRegistry(t)
	start := time.Now().UTC()
	activity := start.UnixMilli()
	agent := presenceAgent("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb")
	agent.LastActivityAt = &activity
	report := PresenceReport{Source: "worker:presence", Sequence: 1, Agents: []PresenceAgent{agent}}
	if _, err := s.db.Exec(`CREATE TRIGGER reject_presence_transition BEFORE INSERT ON amux_presence_outbox BEGIN SELECT RAISE(ABORT,'fixture presence write failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReportPresence(ctx, report, start); err == nil {
		t.Fatal("report accepted without durable transition")
	}
	assertEqual(t, s.db, "SELECT COUNT(*) FROM amux_presence_sources", int64(0))
	assertEqual(t, s.db, "SELECT COUNT(*) FROM amux_presence_agents", int64(0))
	if _, err := s.db.Exec("DROP TRIGGER reject_presence_transition"); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.ReportPresence(ctx, report, start); err != nil || !ok {
		t.Fatalf("same sequence not retryable %v %v", ok, err)
	}
	if _, err := drainPresenceFixture(ctx, s, r, 200); err != nil {
		t.Fatal(err)
	}
	var before int64
	if err := s.db.QueryRow("SELECT COUNT(*) FROM router_events").Scan(&before); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`CREATE TRIGGER reject_idle_event BEFORE INSERT ON router_events WHEN NEW.id='agent.idle' BEGIN SELECT RAISE(ABORT,'fixture idle event failure'); END`); err != nil {
		t.Fatal(err)
	}
	event := fism.Event{ID: "clock.tick", Version: 1, UID: "cccccccc-cccc-4ccc-8ccc-cccccccccccc", Source: "clock", EmittedAt: start.Add(31 * time.Second).UnixMilli(), Payload: []byte(`{}`)}
	if err := s.ReconcileRouterPresence(ctx, r, event); err == nil {
		t.Fatal("clock transition accepted without emitted event")
	}
	if got := onlyPresence(t, s).State; got != "busy" {
		t.Fatalf("failed transition advanced state %s", got)
	}
	assertEqual(t, s.db, "SELECT observed_at FROM amux_presence_clock WHERE id=1", start.UnixMilli())
	assertEqual(t, s.db, "SELECT COUNT(*) FROM router_events", before)
	assertEqual(t, s.db, "SELECT COUNT(*) FROM amux_presence_outbox", int64(0))
	if _, err := s.db.Exec("DROP TRIGGER reject_idle_event"); err != nil {
		t.Fatal(err)
	}
	if err := s.ReconcileRouterPresence(ctx, r, event); err != nil {
		t.Fatal(err)
	}
	if err := s.ReconcileRouterPresence(ctx, r, event); err != nil {
		t.Fatal(err)
	}
	assertEqual(t, s.db, "SELECT COUNT(*) FROM router_events WHERE id='agent.idle'", int64(1))
}

func TestPresenceGoneDoesNotReleaseOfflineNativeTaskOwnership(t *testing.T) {
	s := presenceStore(t, filepath.Join(t.TempDir(), "presence-offline.db"))
	ctx := context.Background()
	start := time.Now().UTC()
	activity := start.UnixMilli()
	agent := presenceAgent("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb")
	agent.Busy = true
	agent.LastActivityAt = &activity
	if ok, err := s.ReportPresence(ctx, PresenceReport{Source: "worker:offline", Sequence: 1, Agents: []PresenceAgent{agent}}, start); err != nil || !ok {
		t.Fatalf("report %v %v", ok, err)
	}
	task, err := s.InsertTask(ctx, TaskInsert{Project: "presence", Title: "Offline execution", Reporter: "fixture"}, &agent.Origin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.TransitionTask(ctx, "presence", task.ID, "in_progress", &agent.Origin); err != nil {
		t.Fatal(err)
	}
	tick := fism.Event{ID: "clock.tick", Version: 1, UID: "dddddddd-dddd-4ddd-8ddd-dddddddddddd", Source: "clock", EmittedAt: start.Add(90 * time.Second).UnixMilli(), Payload: []byte(`{}`)}
	if err := s.ReconcileRouterPresence(ctx, nativePresenceRegistry(t), tick); err != nil {
		t.Fatal(err)
	}
	if got := onlyPresence(t, s).State; got != "gone" {
		t.Fatalf("presence did not expire: %s", got)
	}
	current, err := readTask(ctx, s.db, "presence", task.ID)
	if err != nil || current == nil || current.Status != "in_progress" || current.OwnerOrigin == nil || *current.OwnerOrigin != agent.Origin {
		t.Fatalf("presence expiry reclaimed offline execution: %+v %v", current, err)
	}
}

type gatedPresenceDrain struct {
	*Store
	ready, begun, released, finished chan struct{}
	calls                            int
}

func (p *gatedPresenceDrain) DrainRouterPresenceOutbox(ctx context.Context, r *fism.Registry, limit int) (int, error) {
	p.calls++
	if p.calls == 1 {
		n, err := drainPresenceFixture(ctx, p.Store, r, limit)
		close(p.ready)
		return n, err
	}
	if p.calls == 2 {
		close(p.begun)
		select {
		case <-p.released:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
		n, err := drainPresenceFixture(ctx, p.Store, r, limit)
		if n < limit || err != nil {
			close(p.finished)
		}
		return n, err
	}
	n, err := drainPresenceFixture(ctx, p.Store, r, limit)
	if n < limit || err != nil {
		select {
		case <-p.finished:
		default:
			close(p.finished)
		}
	}
	return n, err
}

func TestPresenceClockWakeDrainsCausalRowsBeyondAtomicBatch(t *testing.T) {
	s := presenceStore(t, filepath.Join(t.TempDir(), "presence-batch.db"))
	ctx := context.Background()
	start := time.Now().UTC()
	activity := start.UnixMilli()
	agents := make([]PresenceAgent, 201)
	for i := range agents {
		agents[i] = presenceAgent(uuid.New().String(), "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb")
		agents[i].LastActivityAt = &activity
	}
	if ok, err := s.ReportPresence(ctx, PresenceReport{Source: "worker:bulk", Sequence: 1, Agents: agents}, start); err != nil || !ok {
		t.Fatalf("report %v %v", ok, err)
	}
	r := nativePresenceRegistry(t)
	for {
		n, err := drainPresenceFixture(ctx, s, r, 200)
		if err != nil {
			t.Fatal(err)
		}
		if n < 200 {
			break
		}
	}
	probe := &gatedPresenceDrain{Store: s, ready: make(chan struct{}), begun: make(chan struct{}), released: make(chan struct{}), finished: make(chan struct{})}
	stop := runOwnedRouterFixture(t, func(ctx context.Context) error { return controllers.RunPresenceSource(ctx, probe, r, s.EventBus()) })
	awaitRouterSignal(t, probe.ready)
	tick := fism.Event{ID: "clock.tick", Version: 1, UID: "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee", Source: "clock", EmittedAt: start.Add(31 * time.Second).UnixMilli(), Payload: []byte(`{}`)}
	if err := s.ReconcileRouterPresence(ctx, r, tick); err != nil {
		t.Fatal(err)
	}
	awaitRouterSignal(t, probe.begun)
	assertEqual(t, s.db, "SELECT COUNT(*) FROM amux_presence_outbox", int64(201))
	close(probe.released)
	completionCtx, cancelCompletion := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancelCompletion()
	select {
	case <-probe.finished:
	case <-completionCtx.Done():
		t.Fatalf("presence source did not settle the causal batch: %v", completionCtx.Err())
	}
	stop()
	assertEqual(t, s.db, "SELECT COUNT(*) FROM amux_presence_outbox", int64(0))
	assertEqual(t, s.db, "SELECT COUNT(*) FROM router_events WHERE id='agent.idle'", int64(201))
	var causal int64
	if err := s.db.QueryRow("SELECT COUNT(*) FROM router_events WHERE id='agent.idle' AND correlation=?", tick.UID).Scan(&causal); err != nil || causal != 201 {
		t.Fatalf("causal rows %d %v", causal, err)
	}
}

type presenceSourceFixture struct {
	*Store
	runtime *fism.Runtime
}

func drainPresenceFixture(ctx context.Context, s *Store, registry *fism.Registry, limit int) (int, error) {
	return (presenceSourceFixture{Store: s}).DrainRouterPresenceOutbox(ctx, registry, limit)
}

func (s presenceSourceFixture) DrainRouterPresenceOutbox(ctx context.Context, registry *fism.Registry, limit int) (int, error) {
	changes, err := s.PublishPresenceChanges(ctx, registry, limit)
	if err != nil {
		return 0, err
	}
	for i, change := range changes {
		var outcomes []fism.Delivery
		if s.runtime != nil {
			outcomes, err = s.runtime.ReconcileEvent(ctx, change.Event)
			if err != nil {
				return i, err
			}
		}
		if err := s.SettlePresenceChange(ctx, change, outcomes); err != nil {
			return i, err
		}
	}
	return len(changes), nil
}
