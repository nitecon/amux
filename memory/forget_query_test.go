package memory

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nitecon/amux/storage"
)

type forgetQueryFixture struct {
	response  *RetrievalResponse
	request   RetrievalRequest
	writes    []PushItem
	failAt    int
	malformed bool
}

func (f *forgetQueryFixture) RetrieveMemories(_ context.Context, project string, req RetrievalRequest) (*RetrievalResponse, error) {
	f.request = req
	return f.response, nil
}
func (f *forgetQueryFixture) PullMemories(context.Context, string, PullRequest) (*PullResponse, error) {
	panic("apply must not pull")
}
func (f *forgetQueryFixture) PushMemoriesWithSource(_ context.Context, project string, _ PushSource, items []PushItem) (*PushResponse, error) {
	f.writes = append(f.writes, items...)
	if f.failAt > 0 && len(f.writes) == f.failAt {
		return nil, errors.New("lost response")
	}
	item := items[0]
	revision := *item.BaseRevision + 1
	hash := strings.Repeat("a", 64)
	if f.malformed {
		return &PushResponse{ProjectIdent: project, Results: []PushResult{{Action: "tombstoned", GatewayMemoryID: item.GatewayMemoryID, ServerRevision: &revision}}}, nil
	}
	return &PushResponse{ProjectIdent: project, Results: []PushResult{{Action: "tombstoned", GatewayMemoryID: item.GatewayMemoryID, ServerRevision: &revision, ContentHash: &hash}}}, nil
}

func TestForgetQueryMalformedReceiptIsUncertain(t *testing.T) {
	id := "abcd1111-0000-4000-8000-000000000001"
	f := &forgetQueryFixture{malformed: true}
	plan := &ForgetQueryPlan{ProjectIdent: "alpha", Query: "q", Items: []ForgetQueryItem{{ID: id, Revision: 1}}}
	result, err := ApplyForgetQueryPlan(t.Context(), f, "alpha", plan)
	if err == nil || result.Items[0].Action != "failed_or_uncertain" || len(f.writes) != 1 {
		t.Fatalf("result=%+v writes=%d err=%v", result, len(f.writes), err)
	}
}
func TestForgetQueryPreviewAndPartialApply(t *testing.T) {
	ids := []string{"abcd1111-0000-4000-8000-000000000001", "abcd2222-0000-4000-8000-000000000002", "abcd3333-0000-4000-8000-000000000003"}
	f := &forgetQueryFixture{response: &RetrievalResponse{ProjectIdent: "alpha"}}
	for i, id := range ids {
		f.response.Results = append(f.response.Results, RetrievalResult{Memory: storage.GatewayMemory{ID: id, ProjectIdent: "alpha", ServerRevision: int64(i + 1), Content: "review me"}, Score: 0.5})
	}
	plan, err := PreviewForgetQuery(t.Context(), f, "alpha", "needle")
	if err != nil || len(plan.Items) != 3 || f.request.Limit != 5 || f.request.OnlyProject != "alpha" {
		t.Fatalf("plan=%+v req=%+v err=%v", plan, f.request, err)
	}
	raw, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := ReadForgetQueryPlan(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	f.failAt = 2
	result, err := ApplyForgetQueryPlan(t.Context(), f, "alpha", decoded)
	if err == nil || len(f.writes) != 2 || result.Items[0].Action != "deleted" || result.Items[1].Action != "failed_or_uncertain" || result.Items[2].Action != "not_attempted" {
		t.Fatalf("result=%+v writes=%d err=%v", result, len(f.writes), err)
	}
	for i, write := range f.writes {
		if *write.GatewayMemoryID != ids[i] || *write.BaseRevision != int64(i+1) || !write.Deleted {
			t.Fatalf("write[%d]=%+v", i, write)
		}
	}
}
func TestForgetQueryRejectsBadPlansAndForeignResults(t *testing.T) {
	id := "abcd1111-0000-4000-8000-000000000001"
	f := &forgetQueryFixture{response: &RetrievalResponse{ProjectIdent: "alpha", Results: []RetrievalResult{{Memory: storage.GatewayMemory{ID: id, ProjectIdent: "beta", ServerRevision: 1}}}}}
	if _, err := PreviewForgetQuery(t.Context(), f, "alpha", "needle"); err == nil {
		t.Fatal("accepted foreign target")
	}
	for _, raw := range []string{`null`, `{"project_ident":"alpha","query":"q"}`, `{"project_ident":"alpha","query":"q","items":[],"extra":1}`, `{"project_ident":"alpha","query":"q","items":[]} {}`} {
		if _, err := ReadForgetQueryPlan(strings.NewReader(raw)); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	plan := &ForgetQueryPlan{ProjectIdent: "alpha", Query: "q", Items: []ForgetQueryItem{{ID: id, Revision: 1}, {ID: id, Revision: 1}}}
	if _, err := ApplyForgetQueryPlan(t.Context(), f, "alpha", plan); err == nil || len(f.writes) != 0 {
		t.Fatalf("duplicate err=%v writes=%v", err, f.writes)
	}
	plan.Items = plan.Items[:1]
	if _, err := ApplyForgetQueryPlan(t.Context(), f, "beta", plan); err == nil || len(f.writes) != 0 {
		t.Fatalf("scope err=%v writes=%v", err, f.writes)
	}
	if _, err := ReadForgetQueryPlan(strings.NewReader(strings.Repeat(" ", forgetPlanMaxBytes+1))); err == nil {
		t.Fatal("accepted oversized plan")
	}
}
