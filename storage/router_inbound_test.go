package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/nitecon/amux/controllers"
	"github.com/nitecon/amux/eventbus"
	"github.com/nitecon/amux/fism"
	"github.com/nitecon/amux/social"
)

func inboundTestEvent(seq, at int64, room, externalID string) fism.Event {
	return fism.Event{
		Seq: seq, ID: "channel.message_received", Version: 1, EmittedAt: at,
		Payload: json.RawMessage(`{"channel_name":"discord","room_id":"` + room + `","message":{"id":"` + externalID + `","content":"hello","author_kind":"human"}}`),
	}
}

func TestIngestRouterInboundMessageAndUnknownRoom(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	if err := s.InsertProject(ctx, Project{Ident: "inbound-project", ChannelName: "discord", RoomID: "room-a"}); err != nil {
		t.Fatal(err)
	}
	sub := s.EventBus().Subscribe(8)
	defer sub.Unsubscribe()
	stop, err := s.IngestRouterInbound(ctx, inboundTestEvent(4, 1234, "unknown", "ignored"))
	if err != nil || !stop {
		t.Fatalf("unknown room stop=%v err=%v", stop, err)
	}
	select {
	case event := <-sub.C:
		t.Fatalf("unknown room published event: %+v", event)
	default:
	}
	stop, err = s.IngestRouterInbound(ctx, inboundTestEvent(4, 1234, "room-a", "external-1"))
	if err != nil || stop {
		t.Fatalf("known room stop=%v err=%v", stop, err)
	}
	select {
	case event := <-sub.C:
		if event.Topic != eventbus.ProjectChanged {
			t.Fatalf("published topic = %q", event.Topic)
		}
	default:
		t.Fatal("accepted message did not publish project change")
	}
	var source, externalID, content, messageType, author string
	var sentAt int64
	var deliver bool
	var confirmed sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT source,external_message_id,content,sent_at,confirmed_at,deliver_to_agents,message_type,author_kind
		FROM messages`).Scan(&source, &externalID, &content, &sentAt, &confirmed, &deliver, &messageType, &author); err != nil {
		t.Fatal(err)
	}
	if source != "user" || externalID != "external-1" || content != "hello" || sentAt != 1234 || confirmed.Valid || deliver || messageType != "message" || author != "human" {
		t.Fatalf("stored message source=%q external=%q content=%q sent_at=%d confirmed=%v deliver=%v type=%q author=%q", source, externalID, content, sentAt, confirmed, deliver, messageType, author)
	}
	var last string
	var cursor int64
	if err := s.db.QueryRowContext(ctx, "SELECT last_msg_id FROM projects WHERE ident='inbound-project'").Scan(&last); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRowContext(ctx, "SELECT event_seq FROM inbound_cursors WHERE project='inbound-project'").Scan(&cursor); err != nil {
		t.Fatal(err)
	}
	if last != "external-1" || cursor != 4 {
		t.Fatalf("last_msg_id=%q cursor=%d", last, cursor)
	}
}

func TestIngestRouterInboundDeduplicatesBeforeCheckpointAndPreservesOlderReplay(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	if err := s.InsertProject(ctx, Project{Ident: "inbound-project", ChannelName: "discord", RoomID: "room-a", LastMsgID: ptr("legacy-head")}); err != nil {
		t.Fatal(err)
	}
	sub := s.EventBus().Subscribe(8)
	defer sub.Unsubscribe()
	// A retained legacy row participates in the same project-scoped external-ID check.
	if _, err := s.db.ExecContext(ctx, `INSERT INTO messages(project_ident,source,external_message_id,content,sent_at)
		VALUES('inbound-project','user','legacy-id','legacy',1)`); err != nil {
		t.Fatal(err)
	}
	if stop, err := s.IngestRouterInbound(ctx, inboundTestEvent(9, 90, "room-a", "newest")); err != nil || stop {
		t.Fatalf("new message stop=%v err=%v", stop, err)
	}
	if stop, err := s.IngestRouterInbound(ctx, inboundTestEvent(2, 20, "room-a", "older")); err != nil || stop {
		t.Fatalf("older replay stop=%v err=%v", stop, err)
	}
	for range 2 {
		select {
		case event := <-sub.C:
			if event.Topic != eventbus.ProjectChanged {
				t.Fatalf("published topic = %q", event.Topic)
			}
		default:
			t.Fatal("committed message did not publish project change")
		}
	}
	if stop, err := s.IngestRouterInbound(ctx, inboundTestEvent(10, 100, "room-a", "newest")); err != nil || stop {
		t.Fatalf("provider redelivery stop=%v err=%v", stop, err)
	}
	if stop, err := s.IngestRouterInbound(ctx, inboundTestEvent(10, 100, "room-a", "legacy-id")); err != nil || stop {
		t.Fatalf("legacy duplicate stop=%v err=%v", stop, err)
	}
	select {
	case event := <-sub.C:
		t.Fatalf("duplicate message published event: %+v", event)
	default:
	}
	var count int
	var cursor int64
	var last string
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM messages WHERE project_ident='inbound-project'").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRowContext(ctx, "SELECT event_seq FROM inbound_cursors WHERE project='inbound-project'").Scan(&cursor); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRowContext(ctx, "SELECT last_msg_id FROM projects WHERE ident='inbound-project'").Scan(&last); err != nil {
		t.Fatal(err)
	}
	if count != 3 || cursor != 9 || last != "newest" {
		t.Fatalf("message count=%d cursor=%d last_msg_id=%q", count, cursor, last)
	}
}

func TestIngestRouterInboundFailureRollsBackWholeMessageAndCursor(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	if err := s.InsertProject(ctx, Project{Ident: "inbound-project", ChannelName: "discord", RoomID: "room-a"}); err != nil {
		t.Fatal(err)
	}
	sub := s.EventBus().Subscribe(8)
	defer sub.Unsubscribe()
	if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER fail_inbound_project_head BEFORE UPDATE OF last_msg_id ON projects
		BEGIN SELECT RAISE(ABORT,'injected inbound head failure'); END`); err != nil {
		t.Fatal(err)
	}
	if stop, err := s.IngestRouterInbound(ctx, inboundTestEvent(1, 1, "room-a", "external")); err == nil || stop {
		t.Fatalf("failure result stop=%v err=%v", stop, err)
	}
	var messages, cursors int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM messages").Scan(&messages); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM inbound_cursors").Scan(&cursors); err != nil {
		t.Fatal(err)
	}
	var last *string
	if err := s.db.QueryRowContext(ctx, "SELECT last_msg_id FROM projects WHERE ident='inbound-project'").Scan(&last); err != nil {
		t.Fatal(err)
	}
	if messages != 0 || cursors != 0 || last != nil {
		t.Fatalf("rollback state messages=%d cursors=%d last=%v", messages, cursors, last)
	}
	select {
	case event := <-sub.C:
		t.Fatalf("failed ingestion published event: %+v", event)
	default:
	}
}

func TestIngestRouterInboundRejectsMalformedPayloadAndEvent(t *testing.T) {
	s := testStore(t)
	for _, raw := range []string{
		`null`, `{}`, `{"channel_name":null,"room_id":"r","message":{"id":"i","content":"c","author_kind":"human"}}`,
		`{"channel_name":"c","room_id":"r","message":{"id":"i","content":"c","author_kind":"human"}} {}`,
	} {
		event := inboundTestEvent(1, 1, "r", "i")
		event.Payload = json.RawMessage(raw)
		if _, err := s.IngestRouterInbound(context.Background(), event); err == nil {
			t.Errorf("accepted malformed payload %s", raw)
		}
	}
	event := inboundTestEvent(1, 1, "r", "i")
	event.Version = 2
	if _, err := s.IngestRouterInbound(context.Background(), event); err == nil {
		t.Fatal("accepted unsupported version")
	}
}

func TestInboundRuntimeFIFOAcrossProjectsSurvivesFailureAndRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "inbound-runtime.db")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, ident := range []string{"first-project", "second-project"} {
		if err := s.InsertProject(ctx, Project{Ident: ident, ChannelName: "fixture", RoomID: ident, Kind: "adhoc"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`CREATE TRIGGER fail_first_inbound_cursor BEFORE UPDATE OF last_msg_id ON projects
		WHEN NEW.last_msg_id='first'
		BEGIN SELECT RAISE(ABORT,'fixture first cursor failed'); END`); err != nil {
		t.Fatal(err)
	}
	newRuntime := func(store *Store) *fism.Runtime {
		t.Helper()
		runtime, err := fism.NewRuntime(store, store.EventBus(), []fism.EventDefinition{controllers.InboundDefinition()}, []fism.Controller{
			controllers.InboundController(store),
			{Definition: fism.ControllerDefinition{ID: "independent", Subscriptions: []fism.Subscription{{Event: "channel.message_received", MinVersion: 1, MaxVersion: 1}}}},
		}, fism.RunConfig{Capacity: 4})
		if err != nil {
			t.Fatal(err)
		}
		return runtime
	}
	runtime := newRuntime(s)
	emit := func(store *Store, registry *fism.Registry, room, id string) fism.Event {
		t.Helper()
		payload, err := json.Marshal(map[string]any{"channel_name": "fixture", "room_id": room,
			"message": map[string]string{"id": id, "content": "Input " + id, "author_kind": "human"}})
		if err != nil {
			t.Fatal(err)
		}
		result, err := store.EmitRouterEvent(ctx, registry, fism.EmitRequest{ID: "channel.message_received", Version: 1, Source: "channel:fixture", Payload: payload})
		if err != nil || !result.Stored {
			t.Fatalf("accept durable input: %+v %v", result, err)
		}
		return result.Event
	}
	first := emit(s, runtime.Registry(), "first-project", "first")
	second := emit(s, runtime.Registry(), "second-project", "second")
	stop := runRouterFixture(t, runtime)
	waitRouterDeliveryState(t, s, first.Seq, "inbound", "retrying")
	waitRouterDeliveryState(t, s, second.Seq, "independent", "completed")
	deliveries, err := s.RouterDeliveries(ctx, second.Seq)
	if err != nil {
		t.Fatal(err)
	}
	for _, delivery := range deliveries {
		if delivery.Plugin == "inbound" && delivery.State != "pending" {
			t.Fatalf("FIFO failure exposed later project input: %+v", delivery)
		}
	}
	assertEqual(t, s.db, "SELECT COUNT(*) FROM messages", int64(0))
	assertEqual(t, s.db, "SELECT COUNT(*) FROM inbound_cursors", int64(0))
	stop()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if _, err := reopened.db.Exec(`DROP TRIGGER fail_first_inbound_cursor;
		UPDATE router_deliveries SET next_attempt_at=0 WHERE plugin='inbound'`); err != nil {
		t.Fatal(err)
	}
	runtime = newRuntime(reopened)
	stop = runRouterFixture(t, runtime)
	defer stop()
	waitRouterDeliveryState(t, reopened, first.Seq, "inbound", "completed")
	waitRouterDeliveryState(t, reopened, second.Seq, "inbound", "completed")
	assertEqual(t, reopened.db, "SELECT COUNT(*) FROM messages", int64(2))
	assertEqual(t, reopened.db, "SELECT external_message_id FROM messages ORDER BY id LIMIT 1", "first")
	assertEqual(t, reopened.db, "SELECT last_msg_id FROM projects WHERE ident='first-project'", "first")
	assertEqual(t, reopened.db, "SELECT last_msg_id FROM projects WHERE ident='second-project'", "second")
	assertEqual(t, reopened.db, "SELECT event_seq FROM inbound_cursors WHERE project='first-project'", first.Seq)
	assertEqual(t, reopened.db, "SELECT event_seq FROM inbound_cursors WHERE project='second-project'", second.Seq)
	redelivery := emit(reopened, runtime.Registry(), "first-project", "first")
	waitRouterDeliveryState(t, reopened, redelivery.Seq, "inbound", "completed")
	assertEqual(t, reopened.db, "SELECT COUNT(*) FROM messages", int64(2))
	assertEqual(t, reopened.db, "SELECT event_seq FROM inbound_cursors WHERE project='first-project'", first.Seq)
	assertEqual(t, reopened.db, "SELECT COUNT(*) FROM messages WHERE source='user' AND author_kind='human' AND deliver_to_agents=0 AND confirmed_at IS NULL", int64(2))
	assertEqual(t, reopened.db, "SELECT COUNT(*) FROM pragma_foreign_key_check", int64(0))
}

type inboundSourceFaultEmitter struct {
	*Store
	failed     chan string
	lostAckUID string
}

func (e *inboundSourceFaultEmitter) EmitRouterEvent(ctx context.Context, registry *fism.Registry, request fism.EmitRequest) (fism.EmitResult, error) {
	result, err := e.Store.AcceptObservation(ctx, registry, request)
	if err != nil {
		select {
		case e.failed <- request.UID:
		default:
		}
		return result, err
	}
	if result.Stored && e.lostAckUID == "" {
		e.lostAckUID = request.UID
		return fism.EmitResult{}, errors.New("fixture committed acknowledgement lost")
	}
	return result, nil
}

func TestInboundSourceStartupBacklogSurvivesPersistenceFailureAndLostCommitAck(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "inbound-source.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	registry, err := fism.NewRegistry([]fism.EventDefinition{controllers.InboundDefinition()}, []fism.ControllerDefinition{
		controllers.InboundController(store).Definition,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `CREATE TRIGGER fail_inbound_source BEFORE INSERT ON router_events
		BEGIN SELECT RAISE(ABORT,'fixture ingress journal failure'); END`); err != nil {
		t.Fatal(err)
	}
	emitter := &inboundSourceFaultEmitter{Store: store, failed: make(chan string, 1)}
	input := make(chan social.InboundEvent, 256)
	sourceDone := make(chan error, 1)
	sourceStopped := make(chan struct{})
	go func() {
		defer close(sourceStopped)
		sourceDone <- controllers.RunInboundSource(ctx, emitter.EmitRouterEvent, registry, input)
	}()
	producerDone := make(chan struct{})
	go func() {
		defer close(producerDone)
		defer close(input)
		for i := range 300 {
			select {
			case <-ctx.Done():
				return
			case input <- social.InboundEvent{ChannelName: "discord", RoomID: "room", Message: social.InboundMessage{
				ID: fmt.Sprintf("%03d", i), Content: "hello", AuthorKind: "human",
			}}:
			}
		}
	}()
	defer func() {
		cancel()
		<-producerDone
		<-sourceStopped
	}()
	var failedUID string
	select {
	case failedUID = <-emitter.failed:
	case <-ctx.Done():
		t.Fatal("source never attempted durable acceptance")
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(input) != cap(input) {
		if time.Now().After(deadline) {
			t.Fatal("failed persistence did not fill the bounded startup queue")
		}
		time.Sleep(time.Millisecond)
	}
	select {
	case <-producerDone:
		t.Fatal("producer bypassed persistence backpressure")
	default:
	}
	assertEqual(t, store.db, "SELECT COUNT(*) FROM router_events WHERE id='channel.message_received'", int64(0))
	if _, err := store.db.ExecContext(ctx, "DROP TRIGGER fail_inbound_source"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-sourceDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("source did not drain the startup backlog")
	}
	<-producerDone
	if emitter.lostAckUID == "" || emitter.lostAckUID != failedUID {
		t.Fatalf("logical input UID changed across failure/commit/replay: failed=%q committed=%q", failedUID, emitter.lostAckUID)
	}
	assertEqual(t, store.db, "SELECT COUNT(*) FROM router_events WHERE id='channel.message_received'", int64(300))
	assertEqual(t, store.db, "SELECT COUNT(*) FROM amux_heartbeat_outbox h JOIN router_events e ON e.uid=h.uid WHERE e.id='channel.message_received'", int64(300))
	assertEqual(t, store.db, "SELECT COUNT(*) FROM router_deliveries", int64(0))
	rows, err := store.db.QueryContext(ctx, `SELECT json_extract(payload,'$.message.id') FROM router_events
		WHERE id='channel.message_received' ORDER BY seq`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for i := range 300 {
		var id string
		if !rows.Next() {
			t.Fatalf("durable prefix ended at message %d", i)
		}
		if err := rows.Scan(&id); err != nil || id != fmt.Sprintf("%03d", i) {
			t.Fatalf("durable source order at %d: id=%q err=%v", i, id, err)
		}
	}
	if rows.Next() || rows.Err() != nil {
		t.Fatalf("unexpected extra event or query failure: %v", rows.Err())
	}
}
