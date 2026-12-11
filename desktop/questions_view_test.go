package desktop

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	fynetest "fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
	"github.com/nitecon/amux/conversation"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
)

func TestQuestionsViewNotifiesOnlyNewQuestionsAfterFirstLoad(t *testing.T) {
	view := newQuestionsView()
	first := []storage.TaskQuestion{{ID: "q1"}}
	if fresh := view.newQuestionIDs(first); len(fresh) != 0 {
		t.Fatalf("initial load notified: %+v", fresh)
	}
	fresh := view.newQuestionIDs([]storage.TaskQuestion{{ID: "q2"}, {ID: "q1"}})
	if len(fresh) != 1 || fresh[0].ID != "q2" || len(view.items) != 2 {
		t.Fatalf("fresh = %+v, items = %+v", fresh, view.items)
	}
	if fresh := view.newQuestionIDs(nil); len(fresh) != 0 || len(view.items) != 0 {
		t.Fatalf("cleared list = %+v, %+v", fresh, view.items)
	}
}

func TestTaskApprovalsAppearInQuestionsAndResolveProviderRequest(t *testing.T) {
	app := fynetest.NewApp()
	defer app.Quit()
	posted := make(chan conversation.Command, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Command conversation.Command `json:"command"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		posted <- body.Command
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	client, err := gatewayclient.New(server.URL, "test-key", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	callbacks := newUICallbacks()
	b := &Browser{ctx: context.Background(), client: client, dispatch: callbacks.dispatch,
		mainView: "Questions", questions: newQuestionsView(), browserStatus: widget.NewLabel(""),
		mainViewButtons: map[string]*widget.Button{"Questions": widget.NewButton("Questions", nil)}}
	approval := storage.ConversationApproval{Project: "demo", TaskID: "task",
		Event: storage.ConversationEvent{ID: "0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b", ConversationID: "thread",
			Event: conversation.Event{Kind: "permission", RequestID: "request", Title: "Run hostname",
				Options: []conversation.PermissionOption{{ID: "accept", Name: "Allow once", Kind: "allow_once"}}}}}
	standalone := approval
	standalone.TaskID = ""
	standalone.Event.ID = "0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5c"
	b.applyServerApprovals([]storage.ConversationApproval{approval, standalone}, nil)
	if b.mainViewButtons["Questions"].Text != "Questions · 1" || len(b.questions.rows.Objects) != 1 {
		t.Fatal("task approval was not shown separately from standalone approval")
	}
	button := findSettingsButton(b.questions.rows, "Allow once")
	if button == nil {
		t.Fatal("Questions has no action for the pending tool")
	}
	button.OnTapped()
	select {
	case command := <-posted:
		if command.Kind != "permission" || command.PermissionEventID != approval.Event.ID || command.OptionID != "accept" {
			t.Fatalf("wrong approval command: %+v", command)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("approval was not sent")
	}
	b.wg.Wait()
	callbacks.pump()
	b.applyServerApprovals(nil, nil)
	if b.mainViewButtons["Questions"].Text != "Questions" || len(b.questions.rows.Objects) != 0 {
		t.Fatal("retired approval remained in Questions")
	}
}

func TestQuestionsButtonLabelShowsOpenCount(t *testing.T) {
	if got := questionsButtonLabel(0); got != "Questions" {
		t.Fatalf("empty label %q", got)
	}
	if got := questionsButtonLabel(3); got != "Questions · 3" {
		t.Fatalf("count label %q", got)
	}
}

func TestQuestionsRefreshKeepsDraftAndSendsAnswerForItsQuestion(t *testing.T) {
	app := fynetest.NewApp()
	defer app.Quit()
	posted := make(chan map[string]string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			_, _ = w.Write([]byte("[]"))
			return
		}
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		posted <- body
		_ = json.NewEncoder(w).Encode(storage.TaskComment{ID: "0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b", TaskID: "t1", Author: "user", AuthorType: "user", Content: storage.TaskAnswerComment("Which branch?", body["content"])})
	}))
	defer server.Close()
	client, err := gatewayclient.New(server.URL, "test-key", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	callbacks := newUICallbacks()
	b := &Browser{ctx: context.Background(), client: client, dispatch: callbacks.dispatch, questions: newQuestionsView()}
	q1 := storage.TaskQuestion{ID: "q1", TaskID: "t1", ProjectIdent: "demo", Question: "Which branch?"}
	b.questions.items = []storage.TaskQuestion{q1}
	b.renderQuestions()
	card := b.questions.cards["q1"]
	card.answer.SetText("Use the branch with")

	// An unchanged refresh, then a new question, must not replace the composer.
	b.renderQuestions()
	b.questions.items = []storage.TaskQuestion{{ID: "q2", TaskID: "t1", ProjectIdent: "demo", Question: "Which release?"}, q1}
	b.renderQuestions()
	if b.questions.cards["q1"] != card || card.answer.Text != "Use the branch with" || len(b.questions.rows.Objects) != 2 || b.questions.rows.Objects[1] != card.object {
		t.Fatalf("refresh replaced the draft: %q", b.questions.cards["q1"].answer.Text)
	}

	card.send(card.answer.Text)
	select {
	case body := <-posted:
		if body["question_id"] != "q1" || body["content"] != "Use the branch with" || body["author_type"] != "user" {
			t.Fatalf("answer not bound to its question: %+v", body)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("answer was not sent")
	}
	b.wg.Wait()
	callbacks.pump() // The answer callback starts the subsequent refresh.
	b.wg.Wait()
	callbacks.pump()
	if status := b.questions.status.Text; strings.HasPrefix(status, "Answer not sent") {
		t.Fatalf("acknowledged answer reported failure: %s", status)
	}
	if b.questions.loading || len(b.questions.items) != 0 {
		t.Fatalf("question refresh did not settle: loading=%v items=%+v", b.questions.loading, b.questions.items)
	}
}
