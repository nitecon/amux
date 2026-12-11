package memory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
)

const forgetQueryLimit = 5
const forgetPlanMaxBytes = 6 << 20

// ForgetQueryPlan is an explicit, reviewable set of current IDs and revisions.
type ForgetQueryPlan struct {
	ProjectIdent string            `json:"project_ident"`
	Query        string            `json:"query"`
	Items        []ForgetQueryItem `json:"items"`
}
type ForgetQueryItem struct {
	ID       string  `json:"id"`
	Revision int64   `json:"revision"`
	Content  string  `json:"content"`
	Score    float32 `json:"score"`
}
type ForgetQueryOutcome struct {
	ID       string      `json:"id"`
	Revision int64       `json:"revision"`
	Action   string      `json:"action"`
	Receipt  *PushResult `json:"receipt,omitempty"`
	Error    string      `json:"error,omitempty"`
}
type ForgetQueryResult struct {
	ProjectIdent string               `json:"project_ident"`
	Items        []ForgetQueryOutcome `json:"items"`
}

type forgetRetrievalTransport interface {
	RetrieveMemories(context.Context, string, RetrievalRequest) (*RetrievalResponse, error)
}

// PreviewForgetQuery searches once. The returned records are limited to the
// explicit scope even when ordinary retrieval also searches other projects.
func PreviewForgetQuery(ctx context.Context, gateway forgetRetrievalTransport, project, query string) (*ForgetQueryPlan, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if gateway == nil || project == "" || projectid.NormalizeIdent(project) != project || strings.TrimSpace(query) == "" {
		return nil, errors.New("forget query requires a selected scope and nonempty query")
	}
	req := RetrievalRequest{Query: query, Limit: forgetQueryLimit, OnlyProject: project}
	if err := ValidateRetrievalRequest(req); err != nil {
		return nil, err
	}
	response, err := gateway.RetrieveMemories(ctx, project, req)
	if err != nil {
		return nil, err
	}
	if response == nil || response.ProjectIdent != project || len(response.Results) > forgetQueryLimit {
		return nil, errors.New("gateway returned an invalid forget preview")
	}
	plan := &ForgetQueryPlan{ProjectIdent: project, Query: query, Items: make([]ForgetQueryItem, 0, len(response.Results))}
	for _, result := range response.Results {
		record := result.Memory
		if record.ProjectIdent != project || record.Tombstone || record.TombstonedAt != nil || ValidateRecordID(record.ID) != nil || record.ServerRevision < 1 {
			return nil, errors.New("gateway returned an invalid or out-of-scope forget target")
		}
		plan.Items = append(plan.Items, ForgetQueryItem{ID: record.ID, Revision: record.ServerRevision, Content: record.Content, Score: result.Score})
	}
	if err := validateForgetQueryPlan(project, plan); err != nil {
		return nil, err
	}
	data, err := json.Marshal(plan)
	if err != nil {
		return nil, err
	}
	if len(data) > forgetPlanMaxBytes {
		return nil, errors.New("forget preview exceeds plan size limit")
	}
	return plan, nil
}

func validateForgetQueryPlan(project string, plan *ForgetQueryPlan) error {
	if plan == nil || project == "" || projectid.NormalizeIdent(project) != project || plan.ProjectIdent != project || strings.TrimSpace(plan.Query) == "" || plan.Items == nil || len(plan.Items) > forgetQueryLimit {
		return errors.New("invalid forget plan or scope")
	}
	if err := ValidateRetrievalRequest(RetrievalRequest{Query: plan.Query, Limit: forgetQueryLimit}); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, item := range plan.Items {
		if ValidateRecordID(item.ID) != nil || item.Revision < 1 || seen[item.ID] {
			return errors.New("forget plan contains an invalid or duplicate target")
		}
		seen[item.ID] = true
	}
	return nil
}

// ReadForgetQueryPlan reads a bounded, strict JSON plan before any mutation.
func ReadForgetQueryPlan(input io.Reader) (*ForgetQueryPlan, error) {
	if input == nil {
		return nil, errors.New("forget plan is required")
	}
	raw, err := io.ReadAll(io.LimitReader(input, forgetPlanMaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > forgetPlanMaxBytes {
		return nil, errors.New("forget plan exceeds size limit")
	}
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	var plan ForgetQueryPlan
	if err := decoder.Decode(&plan); err != nil {
		return nil, fmt.Errorf("invalid forget plan: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, errors.New("forget plan must contain one JSON object")
	}
	if err := validateForgetQueryPlan(plan.ProjectIdent, &plan); err != nil {
		return nil, err
	}
	return &plan, nil
}

// ReadForgetQueryPlanFile uses the same bounded regular-file policy as other
// memory imports. A plan is input only and is never modified.
func ReadForgetQueryPlanFile(ctx context.Context, path string) (*ForgetQueryPlan, error) {
	directory, name := filepath.Split(path)
	if directory == "" {
		directory = "."
	}
	raw, err := storage.ReadBoundedRegularFile(ctx, directory, name, forgetPlanMaxBytes)
	if err != nil {
		return nil, err
	}
	return ReadForgetQueryPlan(bytes.NewReader(raw))
}

// ApplyForgetQueryPlan writes only the reviewed IDs and revisions. It stops at
// the first failure; a transport or malformed-receipt failure is uncertain.
func ApplyForgetQueryPlan(ctx context.Context, gateway RecordTransport, project string, plan *ForgetQueryPlan) (*ForgetQueryResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if gateway == nil {
		return nil, errors.New("gateway memory transport is required")
	}
	if err := validateForgetQueryPlan(project, plan); err != nil {
		return nil, err
	}
	result := &ForgetQueryResult{ProjectIdent: project, Items: make([]ForgetQueryOutcome, len(plan.Items))}
	for i, item := range plan.Items {
		result.Items[i] = ForgetQueryOutcome{ID: item.ID, Revision: item.Revision, Action: "not_attempted"}
	}
	for i, item := range plan.Items {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		id, revision := item.ID, item.Revision
		receipt, err := pushCurrent(ctx, gateway, project, PushSource{}, PushItem{GatewayMemoryID: &id, BaseRevision: &revision, ProjectIdent: &project, Deleted: true, Tombstone: json.RawMessage(`{"deleted":true}`)})
		if err == nil && receipt.Action != "tombstoned" {
			err = errors.New("unexpected forget receipt")
		}
		outcome := &result.Items[i]
		if receipt.Action != "" {
			outcome.Receipt = &receipt
		}
		if err != nil {
			outcome.Action = "failed_or_uncertain"
			if receipt.Action == "conflict" || receipt.Action == "rejected" {
				outcome.Action = receipt.Action
			}
			outcome.Error = err.Error()
			return result, err
		}
		outcome.Action = "deleted"
	}
	return result, nil
}
