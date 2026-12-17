package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nitecon/amux/auth/authn"
	"github.com/nitecon/amux/social"
	"github.com/nitecon/amux/storage"
)

func TestProjectMessageRoomReturnsInternalProjectAndRejectsUnavailableExternal(t *testing.T) {
	store, handler := taskAPI(t)
	if err := store.InsertProject(context.Background(), storage.Project{Ident: "native", ChannelName: "internal", RoomID: "native", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	internal := taskRequest(handler, http.MethodPost, "/v1/projects/native/room", "", nil)
	if internal.Code != http.StatusOK {
		t.Fatalf("internal room status=%d body=%s", internal.Code, internal.Body.String())
	}
	var project storage.Project
	if err := json.Unmarshal(internal.Body.Bytes(), &project); err != nil || project.Ident != "native" || project.ChannelName != "internal" {
		t.Fatalf("internal room project=%+v err=%v", project, err)
	}
	if err := store.InsertProject(context.Background(), storage.Project{Ident: "external", ChannelName: "discord", RoomID: "room-1", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	external := taskRequest(handler, http.MethodPost, "/v1/projects/external/room", "", nil)
	if external.Code != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured external room status=%d body=%s", external.Code, external.Body.String())
	}
	missing := taskRequest(handler, http.MethodPost, "/v1/projects/missing/room", "", nil)
	if missing.Code != http.StatusNotFound {
		t.Fatalf("missing room project status=%d body=%s", missing.Code, missing.Body.String())
	}
}

func TestProjectRegistrationRejectsUnknownExternalChannelWithoutMutation(t *testing.T) {
	store, handler := taskAPI(t)
	response := taskRequest(handler, http.MethodPost, "/v1/projects", `{"ident":"new-project","channel":"discord","repo_url":"https://github.com/example/new-project.git"}`, nil)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("registration status=%d body=%s", response.Code, response.Body.String())
	}
	project, err := store.Project(context.Background(), "new-project")
	if err != nil || project != nil {
		t.Fatalf("unknown channel registration mutated storage: project=%+v err=%v", project, err)
	}
}

func TestAgentProjectMessagesPreserveBodyOriginDefaultsAndThreadReceipts(t *testing.T) {
	store, handler := taskAPI(t)
	for _, request := range []struct {
		body string
		kind string
	}{
		{body: `{"ident":"native"}`, kind: "adhoc"},
		{body: `{"ident":"repo","channel":"internal","repo_url":"https://github.com/example/repo.git"}`, kind: "repo"},
	} {
		response := taskRequest(handler, http.MethodPost, "/v1/projects", request.body, nil)
		if response.Code != http.StatusOK {
			t.Fatalf("register project status=%d body=%s", response.Code, response.Body.String())
		}
		var registered projectRegistration
		if err := json.Unmarshal(response.Body.Bytes(), &registered); err != nil || registered.Kind != request.kind || registered.Channel != "internal" || registered.Room != registered.Ident {
			t.Fatalf("registered project=%+v err=%v", registered, err)
		}
	}
	again := taskRequest(handler, http.MethodPost, "/v1/projects", `{"ident":"native"}`, nil)
	if again.Code != http.StatusOK {
		t.Fatalf("repeat register status=%d body=%s", again.Code, again.Body.String())
	}
	var registeredAgain projectRegistration
	if err := json.Unmarshal(again.Body.Bytes(), &registeredAgain); err != nil || registeredAgain.Ident != "native" || registeredAgain.Room != "native" || registeredAgain.Channel != "internal" || registeredAgain.Kind != "adhoc" {
		t.Fatalf("repeat registration changed native project: %+v err=%v", registeredAgain, err)
	}
	room := taskRequest(handler, http.MethodPost, "/v1/projects/native/room", "", nil)
	if room.Code != http.StatusOK {
		t.Fatalf("native room status=%d body=%s", room.Code, room.Body.String())
	}
	nullRequest := taskRequest(handler, http.MethodPost, "/v1/projects/missing/messages", "null", apiActor())
	if nullRequest.Code != http.StatusBadRequest {
		t.Fatalf("null request status=%d body=%s", nullRequest.Code, nullRequest.Body.String())
	}
	origin := apiActor()
	actor := *origin
	rootBody := "  first line  \n second line "
	root := taskRequest(handler, http.MethodPost, "/v1/projects/native/messages", `{"body":"`+strings.ReplaceAll(rootBody, "\n", `\n`)+`","content":"alias","event_at":0}`, origin)
	if root.Code != http.StatusOK {
		t.Fatalf("send status=%d body=%s", root.Code, root.Body.String())
	}
	var sent agentProjectMessageReceipt
	if err := json.Unmarshal(root.Body.Bytes(), &sent); err != nil || sent.MessageID <= 0 || sent.ParentMessageID != nil || sent.ExternalMessageID != "internal:"+strconv.FormatInt(sent.MessageID, 10) {
		t.Fatalf("send receipt=%+v err=%v", sent, err)
	}
	thread, err := store.GetProjectMessageThread(context.Background(), "native", sent.MessageID)
	if err != nil || thread.Root.Content != rootBody || thread.Root.AgentID == nil || *thread.Root.AgentID != actor.SessionID || thread.Root.Subject == nil || *thread.Root.Subject != "first line" || thread.Root.Hostname == nil || *thread.Root.Hostname != actor.SessionID || thread.Root.EventAt == nil || *thread.Root.EventAt != 0 || thread.Root.ConfirmedAt == nil {
		t.Fatalf("stored root=%+v err=%v", thread, err)
	}
	foreignReply := taskRequest(handler, http.MethodPost, "/v1/projects/repo/messages/"+strconv.FormatInt(sent.MessageID, 10)+"/reply", `{"body":"foreign"}`, origin)
	if foreignReply.Code != http.StatusNotFound {
		t.Fatalf("cross-project reply status=%d body=%s", foreignReply.Code, foreignReply.Body.String())
	}
	foreignList, err := store.ListProjectMessageThreads(context.Background(), "repo", storage.ProjectMessageThreadFilter{State: "all", Limit: 100})
	if err != nil || len(foreignList.Threads) != 0 {
		t.Fatalf("cross-project reply mutated target: %+v err=%v", foreignList, err)
	}

	blankBody := taskRequest(handler, http.MethodPost, "/v1/projects/native/messages", `{"body":"","content":"must not win"}`, origin)
	if blankBody.Code != http.StatusBadRequest {
		t.Fatalf("empty body precedence status=%d body=%s", blankBody.Code, blankBody.Body.String())
	}
	spoof := taskRequest(handler, http.MethodPost, "/v1/projects/native/messages", `{"body":"x","agent_id":"spoof"}`, origin)
	if spoof.Code != http.StatusOK {
		t.Fatalf("unknown sender field status=%d body=%s", spoof.Code, spoof.Body.String())
	}
	var spoofReceipt agentProjectMessageReceipt
	if err := json.Unmarshal(spoof.Body.Bytes(), &spoofReceipt); err != nil {
		t.Fatal(err)
	}
	spoofThread, err := store.GetProjectMessageThread(context.Background(), "native", spoofReceipt.MessageID)
	if err != nil || spoofThread.Root.AgentID == nil || *spoofThread.Root.AgentID != actor.SessionID {
		t.Fatalf("request field changed authenticated sender: thread=%+v err=%v", spoofThread, err)
	}
	noOrigin := taskRequest(handler, http.MethodPost, "/v1/projects/native/messages", `{"body":"no sender"}`, nil)
	if noOrigin.Code != http.StatusBadRequest {
		t.Fatalf("missing native origin status=%d body=%s", noOrigin.Code, noOrigin.Body.String())
	}
	partial := httptestNewTaskRequest(handler, http.MethodPost, "/v1/projects/native/messages", `{"body":"partial"}`, map[string]string{"X-Agent-Session-Id": actor.SessionID})
	if partial.Code != http.StatusBadRequest {
		t.Fatalf("partial native origin status=%d body=%s", partial.Code, partial.Body.String())
	}

	reply := taskRequest(handler, http.MethodPost, "/v1/projects/native/messages/"+strconv.FormatInt(sent.MessageID, 10)+"/reply", `{"content":"reply","subject":"","hostname":" ","event_at":9}`, origin)
	if reply.Code != http.StatusOK {
		t.Fatalf("reply status=%d body=%s", reply.Code, reply.Body.String())
	}
	var replied agentProjectMessageReceipt
	if err := json.Unmarshal(reply.Body.Bytes(), &replied); err != nil || replied.MessageID <= sent.MessageID || replied.ParentMessageID == nil || *replied.ParentMessageID != sent.MessageID {
		t.Fatalf("reply receipt=%+v err=%v", replied, err)
	}
	thread, err = store.GetProjectMessageThread(context.Background(), "native", sent.MessageID)
	if err != nil || len(thread.Replies) != 1 || thread.Replies[0].Content != "reply" || thread.Replies[0].Subject == nil || *thread.Replies[0].Subject != "reply" || thread.Replies[0].Hostname == nil || *thread.Replies[0].Hostname != actor.SessionID || thread.Replies[0].EventAt == nil || *thread.Replies[0].EventAt != 9 {
		t.Fatalf("stored reply thread=%+v err=%v", thread, err)
	}

	action := taskRequest(handler, http.MethodPost, "/v1/projects/native/messages/"+strconv.FormatInt(sent.MessageID, 10)+"/action", `{"message":"action line"}`, origin)
	if action.Code != http.StatusOK {
		t.Fatalf("action status=%d body=%s", action.Code, action.Body.String())
	}
	var acted agentProjectMessageReceipt
	if err := json.Unmarshal(action.Body.Bytes(), &acted); err != nil || acted.ParentMessageID == nil || *acted.ParentMessageID != sent.MessageID {
		t.Fatalf("action receipt=%+v err=%v", acted, err)
	}
	thread, err = store.GetProjectMessageThread(context.Background(), "native", sent.MessageID)
	if err != nil || len(thread.Replies) != 2 || thread.Replies[1].MessageType != "action" || thread.Replies[1].Subject == nil || *thread.Replies[1].Subject != "[ACTION] action line" {
		t.Fatalf("stored action thread=%+v err=%v", thread, err)
	}
	plainAction := taskRequest(handler, http.MethodPost, "/v1/projects/native/messages/"+strconv.FormatInt(sent.MessageID, 10)+"/action", `{"message":"plain subject","subject":""}`, origin)
	if plainAction.Code != http.StatusOK {
		t.Fatalf("blank-subject action status=%d body=%s", plainAction.Code, plainAction.Body.String())
	}
	thread, err = store.GetProjectMessageThread(context.Background(), "native", sent.MessageID)
	if err != nil || len(thread.Replies) != 3 || thread.Replies[2].Subject == nil || *thread.Replies[2].Subject != "plain subject" {
		t.Fatalf("blank action subject was prefixed: thread=%+v err=%v", thread, err)
	}
	ignoredRootAlias := taskRequest(handler, http.MethodPost, "/v1/projects/native/messages", `{"body":"root","message":{"debug":1}}`, origin)
	if ignoredRootAlias.Code != http.StatusOK {
		t.Fatalf("unused root alias status=%d body=%s", ignoredRootAlias.Code, ignoredRootAlias.Body.String())
	}
	ignoredActionAlias := taskRequest(handler, http.MethodPost, "/v1/projects/native/messages/"+strconv.FormatInt(sent.MessageID, 10)+"/action", `{"body":"action","content":123}`, origin)
	if ignoredActionAlias.Code != http.StatusOK {
		t.Fatalf("unused action alias status=%d body=%s", ignoredActionAlias.Code, ignoredActionAlias.Body.String())
	}
	invalidSelectedAlias := taskRequest(handler, http.MethodPost, "/v1/projects/native/messages", `{"body":"body wins","content":123}`, origin)
	if invalidSelectedAlias.Code != http.StatusBadRequest {
		t.Fatalf("wrong-type selected alias status=%d body=%s", invalidSelectedAlias.Code, invalidSelectedAlias.Body.String())
	}
}

func TestUnavailableAgentMessageChannelsDoNotStoreAndParentIsScoped(t *testing.T) {
	store, handler := taskAPI(t)
	ctx := context.Background()
	if err := store.InsertProject(ctx, storage.Project{Ident: "external", ChannelName: "discord", RoomID: "room", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	if err := store.InsertProject(ctx, storage.Project{Ident: "other", ChannelName: "internal", RoomID: "other", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	foreignParent, err := store.CreateHumanProjectMessage(ctx, "other", storage.HumanProjectMessageInput{Content: "foreign root"})
	if err != nil {
		t.Fatal(err)
	}
	origin := apiActor()
	sent := taskRequest(handler, http.MethodPost, "/v1/projects/external/messages", `{"body":"external send"}`, origin)
	if sent.Code != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured external send status=%d body=%s", sent.Code, sent.Body.String())
	}
	crossProject := taskRequest(handler, http.MethodPost, "/v1/projects/external/messages/"+strconv.FormatInt(foreignParent.ID, 10)+"/reply", `{"body":"reply"}`, origin)
	if crossProject.Code != http.StatusNotFound {
		t.Fatalf("cross-project parent status=%d body=%s", crossProject.Code, crossProject.Body.String())
	}
	list, err := store.ListProjectMessageThreads(ctx, "external", storage.ProjectMessageThreadFilter{State: "all", Limit: 100})
	if err != nil || len(list.Threads) != 0 || list.Counts != (storage.ProjectMessageInboxCounts{}) {
		t.Fatalf("unavailable channel stored agent messages: list=%+v err=%v", list, err)
	}
}

func httptestNewTaskRequest(handler http.Handler, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer task-key")
	request.Header.Set("Content-Type", "application/json")
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func TestNativeAgentProjectMessagePreservesExplicitSourceMetadataAndRoomIdentity(t *testing.T) {
	store, handler := taskAPI(t)
	registered := taskRequest(handler, http.MethodPost, "/v1/projects", `{"ident":"native"}`, nil)
	if registered.Code != http.StatusOK {
		t.Fatalf("register status=%d body=%s", registered.Code, registered.Body.String())
	}
	roomResponse := taskRequest(handler, http.MethodPost, "/v1/projects/native/room", "", nil)
	if roomResponse.Code != http.StatusOK {
		t.Fatalf("room status=%d body=%s", roomResponse.Code, roomResponse.Body.String())
	}
	var room storage.Project
	if err := json.Unmarshal(roomResponse.Body.Bytes(), &room); err != nil || room.Ident != "native" || room.RoomID != "native" || room.ChannelName != "internal" || room.Kind != "adhoc" {
		t.Fatalf("native room=%+v err=%v", room, err)
	}

	origin := apiActor()
	body := "  source body stays literal\n"
	request, err := json.Marshal(map[string]any{"body": body, "subject": "Subject", "hostname": "host", "event_at": 123})
	if err != nil {
		t.Fatal(err)
	}
	response := taskRequest(handler, http.MethodPost, "/v1/projects/native/messages", string(request), origin)
	if response.Code != http.StatusOK {
		t.Fatalf("send status=%d body=%s", response.Code, response.Body.String())
	}
	var receipt struct {
		MessageID         int64  `json:"message_id"`
		ExternalMessageID string `json:"external_message_id"`
		ParentMessageID   *int64 `json:"parent_message_id"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &receipt); err != nil || receipt.MessageID <= 0 || receipt.ParentMessageID != nil || receipt.ExternalMessageID != fmt.Sprintf("internal:%d", receipt.MessageID) {
		t.Fatalf("native receipt=%+v err=%v", receipt, err)
	}
	thread, err := store.GetProjectMessageThread(context.Background(), "native", receipt.MessageID)
	if err != nil {
		t.Fatal(err)
	}
	if thread.Root.Content != body || thread.Root.AgentID == nil || *thread.Root.AgentID != origin.SessionID || thread.Root.Subject == nil || *thread.Root.Subject != "Subject" || thread.Root.Hostname == nil || *thread.Root.Hostname != "host" || thread.Root.EventAt == nil || *thread.Root.EventAt != 123 || thread.Root.ExternalMessageID == nil || *thread.Root.ExternalMessageID != receipt.ExternalMessageID || thread.Root.ConfirmedAt == nil {
		t.Fatalf("stored native root=%+v, want literal body, sender, explicit metadata and receipt", thread.Root)
	}
	if len(thread.Confirmations) != 1 || thread.Confirmations[0].AgentID != origin.SessionID {
		t.Fatalf("sender confirmation=%+v, want session %s for message %d", thread.Confirmations, origin.SessionID, receipt.MessageID)
	}
}

type externalMessageCall struct {
	room    string
	parent  *string
	message social.OutboundMessage
	text    string
}

type fakeOutbound struct {
	mu             sync.Mutex
	rooms          []string
	structured     []externalMessageCall
	textMessages   []externalMessageCall
	nextID         int
	failStructured bool
	failText       bool
}

func (f *fakeOutbound) EnsureRoom(_ context.Context, project string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rooms = append(f.rooms, project)
	return "room-" + project, nil
}

func (f *fakeOutbound) Send(_ context.Context, room string, parent *string, message social.OutboundMessage) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.structured = append(f.structured, externalMessageCall{room: room, parent: copyExternalID(parent), message: message})
	if f.failStructured {
		return "", errors.New("structured send failed")
	}
	f.nextID++
	return fmt.Sprintf("provider-%d", f.nextID), nil
}

func (f *fakeOutbound) SendText(_ context.Context, room string, parent *string, text string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.textMessages = append(f.textMessages, externalMessageCall{room: room, parent: copyExternalID(parent), text: text})
	if f.failText {
		return "", errors.New("text send failed")
	}
	f.nextID++
	return fmt.Sprintf("provider-%d", f.nextID), nil
}

func copyExternalID(value *string) *string {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}

func (f *fakeOutbound) snapshot() (rooms []string, structured, text []externalMessageCall) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.rooms...), append([]externalMessageCall(nil), f.structured...), append([]externalMessageCall(nil), f.textMessages...)
}

func TestConfiguredExternalProjectMessagesAndLazyAdhocRooms(t *testing.T) {
	store, _ := taskAPI(t)
	provider := &fakeOutbound{}
	handler, err := New(store, "task-key", HandlerConfig{Channels: map[string]social.Outbound{"external": provider}})
	if err != nil {
		t.Fatal(err)
	}

	repo := taskRequest(handler, http.MethodPost, "/v1/projects", `{"ident":"repo","channel":"external","repo_url":"https://github.com/example/repo.git"}`, nil)
	if repo.Code != http.StatusOK {
		t.Fatalf("external repository registration status=%d body=%s", repo.Code, repo.Body.String())
	}
	var registered projectRegistration
	if err := json.Unmarshal(repo.Body.Bytes(), &registered); err != nil || registered.Room != "room-repo" || registered.Kind != "repo" {
		t.Fatalf("external repository registration=%+v err=%v", registered, err)
	}
	adhoc := taskRequest(handler, http.MethodPost, "/v1/projects", `{"ident":"adhoc","channel":"external"}`, nil)
	if adhoc.Code != http.StatusOK {
		t.Fatalf("external adhoc registration status=%d body=%s", adhoc.Code, adhoc.Body.String())
	}
	if err := json.Unmarshal(adhoc.Body.Bytes(), &registered); err != nil || registered.Room != "" || registered.Kind != "adhoc" {
		t.Fatalf("lazy external adhoc registration=%+v err=%v", registered, err)
	}
	rooms, _, _ := provider.snapshot()
	if len(rooms) != 1 || rooms[0] != "repo" {
		t.Fatalf("rooms after registration=%v, want repository room only", rooms)
	}
	room := taskRequest(handler, http.MethodPost, "/v1/projects/adhoc/room", "", nil)
	if room.Code != http.StatusOK {
		t.Fatalf("lazy adhoc room status=%d body=%s", room.Code, room.Body.String())
	}
	rooms, _, _ = provider.snapshot()
	project, err := store.Project(context.Background(), "adhoc")
	if err != nil || project == nil || project.RoomID != "room-adhoc" || len(rooms) != 2 {
		t.Fatalf("persisted lazy room=%+v ensure calls=%v err=%v", project, rooms, err)
	}

	origin := apiActor()
	rootResponse := taskRequest(handler, http.MethodPost, "/v1/projects/adhoc/messages", `{"body":"root","subject":"Root","hostname":"host","event_at":7}`, origin)
	if rootResponse.Code != http.StatusOK {
		t.Fatalf("external root status=%d body=%s", rootResponse.Code, rootResponse.Body.String())
	}
	var root agentProjectMessageReceipt
	if err := json.Unmarshal(rootResponse.Body.Bytes(), &root); err != nil || root.ExternalMessageID != "provider-1" || root.ParentMessageID != nil {
		t.Fatalf("external root receipt=%+v err=%v", root, err)
	}
	parentPath := fmt.Sprintf("/v1/projects/adhoc/messages/%d/reply", root.MessageID)
	replyResponse := taskRequest(handler, http.MethodPost, parentPath, `{"body":"reply"}`, origin)
	if replyResponse.Code != http.StatusOK {
		t.Fatalf("external reply status=%d body=%s", replyResponse.Code, replyResponse.Body.String())
	}
	var reply agentProjectMessageReceipt
	if err := json.Unmarshal(replyResponse.Body.Bytes(), &reply); err != nil || reply.ExternalMessageID != "provider-2" || reply.ParentMessageID == nil || *reply.ParentMessageID != root.MessageID {
		t.Fatalf("external reply receipt=%+v err=%v", reply, err)
	}
	deepPath := fmt.Sprintf("/v1/projects/adhoc/messages/%d/action", reply.MessageID)
	deepResponse := taskRequest(handler, http.MethodPost, deepPath, `{"body":"deep action"}`, origin)
	if deepResponse.Code != http.StatusOK {
		t.Fatalf("external nested action status=%d body=%s", deepResponse.Code, deepResponse.Body.String())
	}
	var deep agentProjectMessageReceipt
	if err := json.Unmarshal(deepResponse.Body.Bytes(), &deep); err != nil || deep.ExternalMessageID != "provider-3" || deep.ParentMessageID == nil || *deep.ParentMessageID != reply.MessageID {
		t.Fatalf("external nested action receipt=%+v err=%v", deep, err)
	}
	_, structured, _ := provider.snapshot()
	if len(structured) != 3 || structured[0].parent != nil || structured[0].message != (social.OutboundMessage{AgentID: origin.SessionID, Hostname: "host", Subject: "Root", Body: "root", EventAt: 7}) || structured[1].parent == nil || *structured[1].parent != "provider-1" || structured[2].parent == nil || *structured[2].parent != "provider-2" {
		t.Fatalf("structured provider calls=%+v", structured)
	}
	thread, err := store.GetProjectMessageThread(context.Background(), "adhoc", root.MessageID)
	if err != nil || len(thread.Replies) != 1 || thread.Replies[0].ExternalMessageID == nil || *thread.Replies[0].ExternalMessageID != "provider-2" || thread.Replies[0].ParentMessageID == nil || *thread.Replies[0].ParentMessageID != root.MessageID {
		t.Fatalf("stored external thread=%+v err=%v", thread, err)
	}
	storedDeep, err := store.ProjectMessage(context.Background(), "adhoc", deep.MessageID)
	if err != nil || storedDeep.ParentMessageID == nil || *storedDeep.ParentMessageID != reply.MessageID || storedDeep.ExternalMessageID == nil || *storedDeep.ExternalMessageID != "provider-3" {
		t.Fatalf("stored nested action=%+v err=%v", storedDeep, err)
	}

	provider.failStructured = true
	failure := taskRequest(handler, http.MethodPost, "/v1/projects/adhoc/messages", `{"body":"do not store"}`, origin)
	if failure.Code != http.StatusInternalServerError {
		t.Fatalf("provider failure status=%d body=%s", failure.Code, failure.Body.String())
	}
	list, err := store.ListProjectMessageThreads(context.Background(), "adhoc", storage.ProjectMessageThreadFilter{State: "all", Limit: 100})
	if err != nil || len(list.Threads) != 1 || list.Threads[0].ReplyCount != 1 {
		t.Fatalf("provider failure changed stored messages: list=%+v err=%v", list, err)
	}
}

func TestConfiguredHumanExternalDeliveryStoresBeforeSendAndKeepsFailure(t *testing.T) {
	store, _ := taskAPI(t)
	provider := &fakeOutbound{}
	handler, err := New(store, "task-key", HandlerConfig{Channels: map[string]social.Outbound{"external": provider}})
	if err != nil {
		t.Fatal(err)
	}
	register := taskRequest(handler, http.MethodPost, "/v1/projects", `{"ident":"human","channel":"external"}`, nil)
	if register.Code != http.StatusOK {
		t.Fatalf("register status=%d body=%s", register.Code, register.Body.String())
	}
	post := taskRequest(handler, http.MethodPost, "/v1/projects/human/messages/human", `{"content":"  hello  ","author":" Alice "}`, nil)
	if post.Code != http.StatusOK {
		t.Fatalf("human post status=%d body=%s", post.Code, post.Body.String())
	}
	var receipt humanProjectMessageResponse
	if err := json.Unmarshal(post.Body.Bytes(), &receipt); err != nil || !receipt.Delivered || receipt.DeliveryError != nil {
		t.Fatalf("human delivery receipt=%+v err=%v", receipt, err)
	}
	stored, err := store.ProjectMessage(context.Background(), "human", receipt.MessageID)
	if err != nil || stored.ExternalMessageID == nil || *stored.ExternalMessageID != "provider-1" || stored.Content != "hello" {
		t.Fatalf("human stored provider receipt=%+v err=%v", stored, err)
	}
	_, _, raw := provider.snapshot()
	if len(raw) != 1 || raw[0].text != "**Alice** (via gateway): hello" || raw[0].parent != nil {
		t.Fatalf("raw human provider calls=%+v", raw)
	}

	provider.mu.Lock()
	provider.failText = true
	provider.mu.Unlock()
	failed := taskRequest(handler, http.MethodPost, "/v1/projects/human/messages/human", `{"content":"retain me"}`, nil)
	if failed.Code != http.StatusOK || !strings.Contains(failed.Body.String(), "delivery_error") || !strings.Contains(failed.Body.String(), "text send failed") {
		t.Fatalf("failed human delivery status=%d body=%s", failed.Code, failed.Body.String())
	}
	var failedReceipt humanProjectMessageResponse
	if err := json.Unmarshal(failed.Body.Bytes(), &failedReceipt); err != nil || failedReceipt.Delivered || failedReceipt.DeliveryError == nil {
		t.Fatalf("failed human delivery receipt=%+v err=%v", failedReceipt, err)
	}
	failedRow, err := store.ProjectMessage(context.Background(), "human", failedReceipt.MessageID)
	if err != nil || failedRow.Content != "retain me" || failedRow.ExternalMessageID != nil {
		t.Fatalf("failed human send did not retain only durable row: %+v err=%v", failedRow, err)
	}
}

func TestBrowserSessionHumanMessageUsesDisplayNameAndResolvesAsUsername(t *testing.T) {
	store, _, user := browserSessionTestFixture(t)
	ctx := context.Background()
	const project = "browser-human"
	if err := store.InsertProject(ctx, storage.Project{Ident: project, ChannelName: "external", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	parent, err := store.CreateHumanProjectMessage(ctx, project, storage.HumanProjectMessageInput{Content: "parent"})
	if err != nil {
		t.Fatal(err)
	}
	provider := &fakeOutbound{}
	handler, err := New(store, browserSessionTestAPIKey, HandlerConfig{Channels: map[string]social.Outbound{"external": provider}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(handler)
	defer srv.Close()
	token := authn.MintBrowserSession(browserSessionTestAPIKey, *user, time.Now().Add(time.Hour).UnixMilli())
	path := "/v1/projects/" + project + "/messages/human"
	payload := fmt.Sprintf(`{"content":"reply","parent_message_id":%d,"resolve":true}`, parent.ID)
	response, body := browserSessionRequest(t, srv, http.MethodPost, path, payload, token, "", true)
	var receipt humanProjectMessageResponse
	if response.StatusCode != http.StatusOK || json.Unmarshal(body, &receipt) != nil || !receipt.Delivered {
		t.Fatalf("browser reply status=%d body=%s", response.StatusCode, body)
	}
	assertMessageResolution(t, store, project, parent.ID, true, "user:"+user.Username)
	response, body = browserSessionRequest(t, srv, http.MethodPost, path, `{"content":"message","author":" Explicit label "}`, token, "", true)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("browser post status=%d body=%s", response.StatusCode, body)
	}
	_, _, calls := provider.snapshot()
	if len(calls) != 2 || calls[0].text != "**"+user.DisplayName+"** (via gateway): reply" || calls[1].text != "**Explicit label** (via gateway): message" {
		t.Fatalf("browser provider calls=%+v", calls)
	}
}

func TestUnconfiguredExternalAdhocProjectStaysLazyAndUnavailable(t *testing.T) {
	store, handler := taskAPI(t)
	registered := taskRequest(handler, http.MethodPost, "/v1/projects", `{"ident":"lazy","channel":"missing-provider"}`, nil)
	if registered.Code != http.StatusOK {
		t.Fatalf("unconfigured adhoc registration status=%d body=%s", registered.Code, registered.Body.String())
	}
	var project projectRegistration
	if err := json.Unmarshal(registered.Body.Bytes(), &project); err != nil || project.Room != "" || project.Kind != "adhoc" {
		t.Fatalf("unconfigured adhoc registration=%+v err=%v", project, err)
	}
	room := taskRequest(handler, http.MethodPost, "/v1/projects/lazy/room", "", nil)
	if room.Code != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured lazy room status=%d body=%s", room.Code, room.Body.String())
	}
	send := taskRequest(handler, http.MethodPost, "/v1/projects/lazy/messages", `{"body":"no fallback"}`, apiActor())
	if send.Code != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured external send status=%d body=%s", send.Code, send.Body.String())
	}
	list, err := store.ListProjectMessageThreads(context.Background(), "lazy", storage.ProjectMessageThreadFilter{State: "all", Limit: 100})
	if err != nil || len(list.Threads) != 0 {
		t.Fatalf("unconfigured external path stored a message: %+v err=%v", list, err)
	}
}
