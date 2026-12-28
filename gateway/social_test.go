package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nitecon/amux/controllers"
	"github.com/nitecon/amux/fism"
	"github.com/nitecon/amux/social"
	"github.com/nitecon/amux/storage"
)

type registeredDiscordRoom struct {
	id      string
	afterID *string
}

type discordRegistrarFunc func(string, *string) error

func (f discordRegistrarFunc) RegisterRoom(id string, afterID *string) error {
	return f(id, afterID)
}

func TestRegisterSocialRoomsIncludesGlobalAndStoredCursor(t *testing.T) {
	ctx := context.Background()
	store, err := openGatewayFixture(ctx, filepath.Join(t.TempDir(), "rooms.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	last := "message-12"
	projects := []storage.Project{
		{Ident: "normal", ChannelName: "external", RoomID: "room-1", LastMsgID: &last},
		{Ident: "__global__", ChannelName: "external", RoomID: "room-global"},
		{Ident: "blank", ChannelName: "external"},
		{Ident: "other", ChannelName: "discord", RoomID: "room-other"},
	}
	for _, project := range projects {
		if err := store.InsertProject(ctx, project); err != nil {
			t.Fatal(err)
		}
	}
	var got []registeredDiscordRoom
	registrar := discordRegistrarFunc(func(id string, afterID *string) error {
		var cursor *string
		if afterID != nil {
			value := *afterID
			cursor = &value
		}
		got = append(got, registeredDiscordRoom{id: id, afterID: cursor})
		return nil
	})
	if err := registerSocialRooms(ctx, store, "external", registrar); err != nil {
		t.Fatal(err)
	}
	want := []registeredDiscordRoom{{id: "room-1", afterID: &last}, {id: "room-global"}}
	sort.Slice(got, func(i, j int) bool { return got[i].id < got[j].id })
	sort.Slice(want, func(i, j int) bool { return want[i].id < want[j].id })
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("registered rooms=%+v, want %+v", got, want)
	}
}

func TestRegisterDiscordRoomsSkipsInvalidRoomAndContinues(t *testing.T) {
	ctx := context.Background()
	store, err := openGatewayFixture(ctx, filepath.Join(t.TempDir(), "invalid-room.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, project := range []storage.Project{
		{Ident: "bad-room", ChannelName: "discord", RoomID: "invalid"},
		{Ident: "good-room", ChannelName: "discord", RoomID: "123"},
	} {
		if err := store.InsertProject(ctx, project); err != nil {
			t.Fatal(err)
		}
	}
	var registered []string
	registrar := discordRegistrarFunc(func(id string, _ *string) error {
		if id == "invalid" {
			return errors.New("room id is not a snowflake")
		}
		registered = append(registered, id)
		return nil
	})
	if err := registerSocialRooms(ctx, store, "discord", registrar); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(registered, []string{"123"}) {
		t.Fatalf("registered rooms=%v, want later valid room despite invalid legacy room", registered)
	}
}

type fixtureDiscordInbound struct {
	events []social.InboundEvent
	sent   atomic.Int64
	runErr error
}

func (*fixtureDiscordInbound) RegisterRoom(string, *string) error { return nil }

func (p *fixtureDiscordInbound) Run(ctx context.Context, sink chan<- social.InboundEvent) error {
	for _, event := range p.events {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case sink <- event:
			p.sent.Add(1)
		}
	}
	if p.runErr != nil {
		return p.runErr
	}
	<-ctx.Done()
	return ctx.Err()
}

type fixtureRouterEmitter func(context.Context, *fism.Registry, fism.EmitRequest) (fism.EmitResult, error)

func (f fixtureRouterEmitter) EmitRouterEvent(ctx context.Context, registry *fism.Registry, request fism.EmitRequest) (fism.EmitResult, error) {
	return f(ctx, registry, request)
}

func TestDiscordIngressStartsConsumerBeforeLargeSynchronousBackfill(t *testing.T) {
	registry, err := fism.NewRegistry([]fism.EventDefinition{controllers.InboundDefinition()}, []fism.ControllerDefinition{{
		ID: "inbound", Subscriptions: []fism.Subscription{{Event: controllers.InboundMessageReceivedID, MinVersion: 1, MaxVersion: 1}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	provider := &fixtureDiscordInbound{}
	for i := range 300 {
		provider.events = append(provider.events, social.InboundEvent{ChannelName: "discord", RoomID: "123", Message: social.InboundMessage{
			ID: fmt.Sprintf("message-%03d", i), Content: fmt.Sprintf("body-%03d", i), AuthorKind: "human",
		}})
	}
	var mu sync.Mutex
	released := false
	var failedUIDs []string
	failedEmit := make(chan struct{})
	var accepted []fism.EmitRequest
	emitter := fixtureRouterEmitter(func(_ context.Context, _ *fism.Registry, request fism.EmitRequest) (fism.EmitResult, error) {
		mu.Lock()
		defer mu.Unlock()
		if !released {
			failedUIDs = append(failedUIDs, request.UID)
			if len(failedUIDs) == 1 {
				close(failedEmit)
			}
			return fism.EmitResult{}, errors.New("fixture journal unavailable")
		}
		accepted = append(accepted, request)
		return fism.EmitResult{Stored: true}, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	ingress := startSocialIngress(ctx, "discord", provider, emitter.EmitRouterEvent, registry)
	deadline := time.Now().Add(3 * time.Second)
	for provider.sent.Load() < socialInboundQueueSize+1 {
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("synchronous provider backfill deadlocked before consumer startup")
		}
		time.Sleep(time.Millisecond)
	}
	select {
	case <-failedEmit:
	case <-time.After(time.Until(deadline)):
		cancel()
		t.Fatal("provider backfill did not reach the failing emitter")
	}
	mu.Lock()
	if len(failedUIDs) == 0 {
		mu.Unlock()
		cancel()
		t.Fatal("provider backfill did not reach the failing emitter")
	}
	released = true
	mu.Unlock()
	for {
		mu.Lock()
		count := len(accepted)
		mu.Unlock()
		if count == len(provider.events) && provider.sent.Load() == int64(len(provider.events)) {
			break
		}
		if time.Now().After(deadline.Add(10 * time.Second)) {
			cancel()
			t.Fatalf("backfill drain stalled: accepted=%d sent=%d", count, provider.sent.Load())
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	if err := <-ingress.providerDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("provider shutdown error=%v", err)
	}
	if err := <-ingress.sourceDone; err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(failedUIDs) == 0 || failedUIDs[0] != accepted[0].UID {
		t.Fatalf("first event UID changed across emit retry: failed=%v accepted=%q", failedUIDs, accepted[0].UID)
	}
	for _, uid := range failedUIDs {
		if uid != failedUIDs[0] {
			t.Fatalf("first event UID changed across emit retries: %v", failedUIDs)
		}
	}
	for i, request := range accepted {
		if request.Source != "channel:discord" || request.ID != controllers.InboundMessageReceivedID {
			t.Fatalf("accepted[%d] request=%+v", i, request)
		}
		payload, err := controllers.DecodeInboundPayload(request.Payload)
		if err != nil || payload.Message.ID != fmt.Sprintf("message-%03d", i) {
			t.Fatalf("accepted[%d] payload=%+v err=%v", i, payload, err)
		}
	}
}

func TestDiscordProviderFailureDrainsIngressWithoutStoppingRuntime(t *testing.T) {
	registry, err := fism.NewRegistry([]fism.EventDefinition{controllers.InboundDefinition()}, []fism.ControllerDefinition{{
		ID: "inbound", Subscriptions: []fism.Subscription{{Event: controllers.InboundMessageReceivedID, MinVersion: 1, MaxVersion: 1}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	store, err := openGatewayFixture(context.Background(), filepath.Join(t.TempDir(), "provider-failure.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	handler, err := NewHandler(store, "fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	failure := errors.New("fixture Discord gateway failure")
	provider := &fixtureDiscordInbound{runErr: failure, events: []social.InboundEvent{{
		ChannelName: "discord", RoomID: "123", Message: social.InboundMessage{ID: "queued", Content: "body", AuthorKind: "human"},
	}}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	serveDone := make(chan error, 1)
	go func() { serveDone <- Serve(ctx, listener, handler, time.Second) }()
	var accepted atomic.Int64
	emitter := fixtureRouterEmitter(func(context.Context, *fism.Registry, fism.EmitRequest) (fism.EmitResult, error) {
		accepted.Add(1)
		return fism.EmitResult{Stored: true}, nil
	})
	ingress := startSocialIngress(ctx, "discord", provider, emitter.EmitRouterEvent, registry)
	if err := <-ingress.providerDone; !errors.Is(err, failure) {
		t.Fatalf("provider error=%v, want fixture failure", err)
	}
	if err := <-ingress.sourceDone; err != nil {
		t.Fatal(err)
	}
	if accepted.Load() != 1 {
		t.Fatalf("durably accepted buffered events=%d, want 1", accepted.Load())
	}
	if err := ctx.Err(); err != nil {
		t.Fatalf("provider failure stopped shared server runtime: %v", err)
	}
	request, err := http.NewRequest(http.MethodGet, "http://"+listener.Addr().String()+"/v1/projects", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer fixture-key")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("native API unavailable after Discord failure: %v", err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("native API status after Discord failure=%d, want 200", response.StatusCode)
	}
	cancel()
	if err := <-serveDone; err != nil {
		t.Fatalf("shutdown native API: %v", err)
	}
}

func TestConfiguredDiscordProjectMessagesUseProviderRoomsAndReceipts(t *testing.T) {
	var mu sync.Mutex
	var providerCalls []string
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		providerCalls = append(providerCalls, r.Method+" "+r.URL.Path)
		if r.Header.Get("Authorization") != "Bot synthetic-token" {
			t.Error("provider request lacks synthetic bot authorization")
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /guilds/100/channels":
			fmt.Fprint(w, `[]`)
		case "POST /guilds/100/channels":
			var input struct {
				Name string `json:"name"`
				Type int    `json:"type"`
			}
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input.Name != "external" || input.Type != 0 {
				t.Errorf("invalid room creation: %+v %v", input, err)
			}
			fmt.Fprint(w, `{"id":"111","name":"external","type":0}`)
		case "POST /channels/111/messages":
			var input struct {
				Content   string            `json:"content"`
				Embeds    []json.RawMessage `json:"embeds"`
				Reference *struct {
					MessageID string `json:"message_id"`
				} `json:"message_reference"`
			}
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				t.Error(err)
			}
			switch len(providerCalls) {
			case 3:
				if len(input.Embeds) != 1 || input.Reference != nil || input.Content != "" {
					t.Errorf("root did not use structured provider send: %+v", input)
				}
				fmt.Fprint(w, `{"id":"222","channel_id":"111"}`)
			case 4:
				if len(input.Embeds) != 1 || input.Reference == nil || input.Reference.MessageID != "222" {
					t.Errorf("reply lost provider parent: %+v", input)
				}
				fmt.Fprint(w, `{"id":"333","channel_id":"111"}`)
			case 5:
				if len(input.Embeds) != 0 || input.Content != "**Reviewer** (via gateway): human reply" || input.Reference == nil || input.Reference.MessageID != "222" {
					t.Errorf("human post lost raw body or normalized provider parent: %+v", input)
				}
				fmt.Fprint(w, `{"id":"444","channel_id":"111"}`)
			default:
				t.Errorf("unexpected provider send count: %d", len(providerCalls))
				w.WriteHeader(http.StatusInternalServerError)
			}
		default:
			t.Errorf("unexpected provider operation: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer provider.Close()
	discord, err := social.NewDiscord(social.DiscordConfig{Token: "synthetic-token", GuildID: "100", APIBaseURL: provider.URL, HTTPClient: provider.Client()})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	store, err := openGatewayFixture(ctx, filepath.Join(t.TempDir(), "discord.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	handler, err := New(store, "task-key", HandlerConfig{Channels: map[string]social.Outbound{"discord": discord}})
	if err != nil {
		t.Fatal(err)
	}
	registered := taskRequest(handler, http.MethodPost, "/v1/projects", `{"ident":"external","channel":"discord","repo_url":"https://github.com/example/external.git"}`, nil)
	if registered.Code != http.StatusOK {
		t.Fatalf("register: %d %s", registered.Code, registered.Body.String())
	}
	var project projectRegistration
	if err := json.Unmarshal(registered.Body.Bytes(), &project); err != nil || project.Channel != "discord" || project.Room != "111" || project.Kind != "repo" {
		t.Fatalf("provider room not persisted: %+v %v", project, err)
	}
	send := func(path, body string) agentProjectMessageReceipt {
		t.Helper()
		response := taskRequest(handler, http.MethodPost, path, body, apiActor())
		var receipt agentProjectMessageReceipt
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &receipt) != nil {
			t.Fatalf("send: %d %s", response.Code, response.Body.String())
		}
		return receipt
	}
	root := send("/v1/projects/external/messages", `{"body":"root"}`)
	reply := send(fmt.Sprintf("/v1/projects/external/messages/%d/reply", root.MessageID), `{"body":"reply"}`)
	if root.ExternalMessageID != "222" || reply.ExternalMessageID != "333" || reply.ParentMessageID == nil || *reply.ParentMessageID != root.MessageID {
		t.Fatalf("provider receipts not retained: root=%+v reply=%+v", root, reply)
	}
	human := taskRequest(handler, http.MethodPost, "/v1/projects/external/messages/human", fmt.Sprintf(`{"content":" human reply ","author":" Reviewer ","parent_message_id":%d}`, reply.MessageID), nil)
	var humanReceipt humanProjectMessageResponse
	if human.Code != http.StatusOK || json.Unmarshal(human.Body.Bytes(), &humanReceipt) != nil || !humanReceipt.Delivered || humanReceipt.ParentMessageID == nil || *humanReceipt.ParentMessageID != root.MessageID {
		t.Fatalf("human delivery: %d %s", human.Code, human.Body.String())
	}
	for id, external := range map[int64]string{root.MessageID: "222", reply.MessageID: "333", humanReceipt.MessageID: "444"} {
		message, err := store.ProjectMessage(ctx, "external", id)
		if err != nil || message == nil || message.ExternalMessageID == nil || *message.ExternalMessageID != external {
			t.Fatalf("stored provider receipt %d: %+v %v", id, message, err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(providerCalls) != 5 {
		t.Fatalf("unexpected provider calls: %+v", providerCalls)
	}
}
