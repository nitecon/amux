package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
)

const recordPageSize uint64 = 500

var (
	ErrRecordNotFound         = errors.New("gateway memory was not found")
	ErrRecordConflict         = errors.New("gateway memory changed during the operation")
	ErrDocumentUpdateNeedsOKF = errors.New("changing this document-backed memory requires a coordinated OKF document update")
	ErrRecordPageTooLarge     = errors.New("gateway response exceeds wire limit")
	ErrRecordNoOKF            = errors.New("gateway memory has no stored OKF document snapshot")
)

type RecordScope string

const (
	ProjectScope RecordScope = "project"
	GlobalScope  RecordScope = "global"
)

// RecordTransport is the existing authenticated gateway memory transport used
// by current-record operations. Implementations provide revision pages and
// revision-checked writes; records stay authoritative on the gateway.
type RecordTransport interface {
	PullMemories(context.Context, string, PullRequest) (*PullResponse, error)
	PushMemoriesWithSource(context.Context, string, PushSource, []PushItem) (*PushResponse, error)
}

// RecordProject resolves an explicitly selected project or global scope to the
// gateway route identifier. Project identifiers are gateway IDs, not checkout
// IDs; callers must not infer a gateway project from the working directory.
func RecordProject(project string, scope RecordScope) (string, error) {
	project = projectid.NormalizeIdent(project)
	switch scope {
	case ProjectScope:
		if project == "" {
			return "", errors.New("select a gateway project with --project")
		}
		if project == GlobalScopeIdent {
			return "", errors.New("the global memory scope requires --scope global")
		}
		return project, nil
	case GlobalScope:
		if project != "" {
			return "", errors.New("--project cannot be combined with --scope global")
		}
		return GlobalScopeIdent, nil
	default:
		return "", fmt.Errorf("unknown memory scope %q", scope)
	}
}

// CurrentOKFDocument returns the stored document snapshot without changing its
// source identifiers or interpreting its relationships.
func CurrentOKFDocument(ctx context.Context, gateway RecordTransport, project, id string) (string, error) {
	record, err := CurrentRecord(ctx, gateway, project, id)
	if err != nil {
		return "", err
	}
	return currentRecordOKFDocument(record)
}

func currentRecordOKFDocument(record storage.GatewayMemory) (string, error) {
	item := PushItem{OKF: record.OKF, ConceptHash: record.ConceptHash}
	if !item.okfPresent() {
		return "", ErrRecordNoOKF
	}
	if err := validateGatewayMemoryOKF(item); err != nil {
		return "", fmt.Errorf("invalid stored OKF envelope: %w", err)
	}
	var envelope struct {
		Document string `json:"document"`
	}
	if err := json.Unmarshal(record.OKF, &envelope); err != nil {
		return "", fmt.Errorf("invalid stored OKF envelope: %w", err)
	}
	return envelope.Document, nil
}

// CurrentRecords returns all active current records using revision pages.
// Deleted records are absent from the reconciled scope snapshot.
func CurrentRecords(ctx context.Context, gateway RecordTransport, project string) ([]storage.GatewayMemory, error) {
	latest := make(map[string]storage.GatewayMemory)
	tombstones := make(map[string]int64)
	err := walkCurrentRecordPages(ctx, gateway, project, func(record storage.GatewayMemory) bool {
		if current, exists := latest[record.ID]; !exists || record.ServerRevision > current.ServerRevision {
			latest[record.ID] = record
		}
		return true
	}, func(tombstone Tombstone) {
		if tombstone.ServerRevision > tombstones[tombstone.GatewayMemoryID] {
			tombstones[tombstone.GatewayMemoryID] = tombstone.ServerRevision
		}
	})
	if err != nil {
		return nil, err
	}
	records := make([]storage.GatewayMemory, 0, len(latest))
	for id, record := range latest {
		if tombstones[id] >= record.ServerRevision && tombstones[id] != 0 {
			continue
		}
		records = append(records, record)
	}
	sort.Slice(records, func(i, j int) bool { return records[i].ID < records[j].ID })
	return records, nil
}

// CurrentRecord resolves an exact canonical gateway memory UUID in the
// selected scope. It deliberately does not accept prefixes or consult
// client-side state.
func CurrentRecord(ctx context.Context, gateway RecordTransport, project, id string) (storage.GatewayMemory, error) {
	if err := ValidateRecordID(id); err != nil {
		return storage.GatewayMemory{}, err
	}
	var found storage.GatewayMemory
	matched := false
	err := walkCurrentRecords(ctx, gateway, project, func(record storage.GatewayMemory) bool {
		if record.ID != id {
			return true
		}
		found, matched = record, true
		return false
	})
	if err != nil {
		return storage.GatewayMemory{}, err
	}
	if !matched {
		return storage.GatewayMemory{}, ErrRecordNotFound
	}
	return found, nil
}

func walkCurrentRecords(ctx context.Context, gateway RecordTransport, project string, visit func(storage.GatewayMemory) bool) error {
	return walkCurrentRecordPages(ctx, gateway, project, visit, nil)
}

func walkCurrentRecordPages(ctx context.Context, gateway RecordTransport, project string, visit func(storage.GatewayMemory) bool, visitTombstone func(Tombstone)) error {
	if gateway == nil {
		return errors.New("gateway memory transport is required")
	}
	project = projectid.NormalizeIdent(project)
	if project == "" {
		return errors.New("gateway memory project is required")
	}
	for attempt := 0; attempt < 2; attempt++ {
		since := int64(0)
		pageSize := recordPageSize
		var revision int64
		first := true
		var records []storage.GatewayMemory
		var tombstones []Tombstone
		changed := false
		for {
			page, err := gateway.PullMemories(ctx, project, PullRequest{SinceRevision: &since, PageSize: &pageSize, IncludeTombstones: true})
			if err != nil {
				if errors.Is(err, ErrRecordPageTooLarge) && pageSize > 1 {
					pageSize = max(1, pageSize/2)
					continue
				}
				return err
			}
			if page == nil || projectid.NormalizeIdent(page.ProjectIdent) != project {
				return errors.New("gateway returned a memory page for a different project")
			}
			if first {
				revision = page.ServerRevision
				first = false
			} else if page.ServerRevision != revision {
				changed = true
				break
			}
			records = append(records, page.Memories...)
			tombstones = append(tombstones, page.Tombstones...)
			if !page.HasMore {
				break
			}
			if page.NextSinceRevision <= since {
				return errors.New("gateway memory pagination did not advance")
			}
			since = page.NextSinceRevision
		}
		if changed {
			continue
		}
		for _, record := range records {
			if !visit(record) {
				return nil
			}
		}
		if visitTombstone != nil {
			for _, tombstone := range tombstones {
				visitTombstone(tombstone)
			}
		}
		return nil
	}
	return errors.New("gateway memory snapshot changed during pagination")
}

// StoreRequest describes new content and optional descriptive source metadata.
type StoreRequest struct {
	Content    string
	MemoryType string
	Tags       []string
	Agent      *string
	SourceFile *string
}

// StoreCurrent creates one durable current record. The historical user default
// applies to explicit project and global scopes.
func StoreCurrent(ctx context.Context, gateway OKFDocumentTransport, project string, request StoreRequest) (PushResult, error) {
	content, memoryType, tags := request.Content, request.MemoryType, request.Tags
	if err := ctx.Err(); err != nil {
		return PushResult{}, err
	}
	if gateway == nil {
		return PushResult{}, errors.New("gateway memory transport is required")
	}
	project = projectid.NormalizeIdent(project)
	if project == "" {
		return PushResult{}, errors.New("gateway memory project is required")
	}
	if strings.TrimSpace(content) == "" {
		return PushResult{}, errors.New("memory content is required")
	}
	if !validStoreSource(request.Agent, request.SourceFile) {
		return PushResult{}, errors.New("memory source metadata must be valid UTF-8")
	}
	memoryType = strings.TrimSpace(memoryType)
	if memoryType == "" {
		memoryType = "user"
	}
	memoryType, err := normalizedGatewayMemoryType(memoryType, project == GlobalScopeIdent)
	if err != nil {
		return PushResult{}, err
	}
	tags = cleanGatewayMemoryTags(tags)
	encodedType, err := json.Marshal(memoryType)
	if err != nil {
		return PushResult{}, err
	}
	encodedConceptType, err := json.Marshal("Agent Memory/" + memoryType)
	if err != nil {
		return PushResult{}, err
	}
	encodedTags, err := json.Marshal(tags)
	if err != nil {
		return PushResult{}, err
	}
	document := "---\ntype: " + string(encodedConceptType) + "\ntags: " + string(encodedTags) + "\nx-agent-memory:\n  memory_type: " + string(encodedType) + "\n---\n" + content
	if len(document) > okfCodecMaxDocumentBytes {
		return PushResult{}, fmt.Errorf("memory document exceeds OKF byte limit")
	}
	parsed, err := semanticParseConcept(document)
	if err != nil {
		return PushResult{}, err
	}
	if parsed.fields["body"] != content {
		return PushResult{}, errors.New("memory content cannot be represented exactly")
	}
	created, err := gateway.CreateMemoryOKF(ctx, project, OKFCreateRequest{Document: document, Enrich: true, Agent: request.Agent, SourceFile: request.SourceFile})
	if err != nil {
		return PushResult{}, err
	}
	if created == nil || !created.Created || created.DryRun || created.SemanticRevision != 1 || created.ServerRevision < 1 || ValidateRecordID(created.GatewayMemoryID) != nil {
		return PushResult{}, errors.New("memory store outcome uncertain: invalid gateway response")
	}
	id, revision, hash := created.GatewayMemoryID, created.ServerRevision, memoryHash(content)
	return PushResult{Action: "created", GatewayMemoryID: &id, ServerRevision: &revision, ContentHash: &hash}, nil
}

func validStoreSource(agent, sourceFile *string) bool {
	return (agent == nil || utf8.ValidString(*agent)) && (sourceFile == nil || utf8.ValidString(*sourceFile))
}

// UpdateCurrent replaces the supplied fields of one current record using the
// revision read from the gateway; omitted fields stay unchanged. It is the
// single update path for the CLI and MCP adapters. A document-backed record
// has its OKF document rewritten in the same write.
func UpdateCurrent(ctx context.Context, gateway RecordTransport, project, id string, content *string, memoryType *string, tags *[]string) (PushResult, error) {
	if content == nil && memoryType == nil && tags == nil {
		return PushResult{}, errors.New("memory update requires at least one of content, memory type or tags")
	}
	if content != nil && strings.TrimSpace(*content) == "" {
		return PushResult{}, errors.New("memory content cannot be empty")
	}
	project = projectid.NormalizeIdent(project)
	if memoryType != nil {
		if _, err := normalizedGatewayMemoryType(*memoryType, project == GlobalScopeIdent); err != nil {
			return PushResult{}, err
		}
	}
	current, err := CurrentRecord(ctx, gateway, project, id)
	if err != nil {
		return PushResult{}, err
	}
	if len(current.OKF) != 0 || current.ConceptHash != nil {
		return updateStructuredCurrent(ctx, gateway, project, current, content, memoryType, tags)
	}
	updatedContent := current.Content
	if content != nil {
		updatedContent = *content
	}
	contentChanged := updatedContent != current.Content
	if memoryType != nil {
		normalizedType := strings.ToLower(strings.TrimSpace(*memoryType))
		if normalizedType == current.MemoryType {
			memoryType = nil
		} else {
			memoryType = &normalizedType
		}
	}
	tagsChanged := false
	if tags != nil {
		normalizedTags := cleanGatewayMemoryTags(*tags)
		tagsChanged = !slices.Equal(normalizedTags, current.Tags)
		if !tagsChanged {
			tags = nil
		} else {
			tags = &normalizedTags
		}
	}
	if !contentChanged && memoryType == nil && !tagsChanged {
		id, revision, hash := current.ID, current.ServerRevision, current.ContentHash
		return PushResult{Action: "unchanged", GatewayMemoryID: &id, ServerRevision: &revision, ContentHash: &hash}, nil
	}
	baseRevision := current.ServerRevision
	projectField := project
	item := PushItem{
		GatewayMemoryID: &current.ID,
		BaseRevision:    &baseRevision,
		ProjectIdent:    &projectField,
		Content:         &updatedContent,
		MemoryType:      memoryType,
		Tags:            tags,
		ClientCreatedAt: current.ClientCreatedAt,
		ClientUpdatedAt: current.ClientUpdatedAt,
	}
	if provenance := gatewayMemoryProvenance(current.Provenance); len(provenance) != 0 {
		item.Provenance = provenance
	}
	return pushCurrent(ctx, gateway, project, recordPushSource(current), item)
}

// ForgetCurrent deletes the current record if its revision is unchanged.
func ForgetCurrent(ctx context.Context, gateway RecordTransport, project, id string) (PushResult, error) {
	project = projectid.NormalizeIdent(project)
	current, err := CurrentRecord(ctx, gateway, project, id)
	if err != nil {
		return PushResult{}, err
	}
	baseRevision := current.ServerRevision
	projectField := project
	return pushCurrent(ctx, gateway, project, recordPushSource(current), PushItem{
		GatewayMemoryID: &current.ID,
		BaseRevision:    &baseRevision,
		ProjectIdent:    &projectField,
		Deleted:         true,
		Tombstone:       json.RawMessage(`{"deleted":true}`),
	})
}

// recordPushSource forwards the record's existing gateway source metadata on
// mutation because this command has no new authenticated agent attribution.
// It preserves the recorded origin; it does not claim that origin edited the
// record again.
func recordPushSource(record storage.GatewayMemory) PushSource {
	return PushSource{
		AgentID: record.SourceAgentID, Hostname: record.SourceHostname,
		ClientID: record.SourceClient, ClientVersion: record.SourceClientVersion,
	}
}

func gatewayMemoryProvenance(value any) json.RawMessage {
	if value == nil {
		return nil
	}
	raw, err := json.Marshal(value)
	if err != nil || string(raw) == "null" {
		return nil
	}
	return raw
}

func pushCurrent(ctx context.Context, gateway RecordTransport, project string, source PushSource, item PushItem) (PushResult, error) {
	if gateway == nil {
		return PushResult{}, errors.New("gateway memory transport is required")
	}
	response, err := gateway.PushMemoriesWithSource(ctx, project, source, []PushItem{item})
	if err != nil {
		return PushResult{}, err
	}
	if response == nil || projectid.NormalizeIdent(response.ProjectIdent) != project || len(response.Results) != 1 {
		return PushResult{}, errors.New("gateway returned an invalid memory push response")
	}
	result := response.Results[0]
	switch result.Action {
	case "created", "updated", "linked", "tombstoned":
		if result.Error == nil && result.Conflict == nil {
			if err := validateSuccessfulPushReceipt(result, item); err != nil {
				return result, err
			}
			return result, nil
		}
	case "conflict", "rejected":
	default:
		return result, fmt.Errorf("gateway returned unknown memory action %q", result.Action)
	}
	return result, &RecordMutationError{Result: result}
}

func validateSuccessfulPushReceipt(result PushResult, item PushItem) error {
	if result.GatewayMemoryID == nil {
		return errors.New("gateway memory push receipt is missing its gateway memory ID")
	}
	parsedID, err := uuid.Parse(*result.GatewayMemoryID)
	if err != nil || parsedID.String() != *result.GatewayMemoryID {
		return errors.New("gateway memory push receipt has an invalid gateway memory ID")
	}
	if item.GatewayMemoryID != nil && *result.GatewayMemoryID != *item.GatewayMemoryID {
		return errors.New("gateway memory push receipt ID does not match the requested memory")
	}
	if result.ServerRevision == nil || *result.ServerRevision <= 0 {
		return errors.New("gateway memory push receipt is missing a positive server revision")
	}
	if result.ContentHash == nil || !validMemoryHash(*result.ContentHash) {
		return errors.New("gateway memory push receipt has an invalid content hash")
	}
	return nil
}

type RecordMutationError struct {
	Result PushResult
}

func (e *RecordMutationError) Error() string {
	if e.Result.Action == "conflict" {
		return ErrRecordConflict.Error()
	}
	if e.Result.Error != nil {
		return *e.Result.Error
	}
	return "gateway rejected the memory mutation"
}

func (e *RecordMutationError) Unwrap() error {
	if e.Result.Action == "conflict" {
		return ErrRecordConflict
	}
	return nil
}
