package memory

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	projectid "github.com/nitecon/amux/identity/project"
	"github.com/nitecon/amux/storage"
)

const PushBatchLimit = 500

const (
	OKFMaxEnvelopeBytes = 1 << 20
	OKFMaxDocumentBytes = 512 << 10
	OKFMaxDepth         = 16
	OKFMaxNodes         = 16384
)

type PushSource struct {
	AgentID, Hostname, ClientID, ClientVersion *string
}

// stamp records the caller as the writer of a changed record. A source without
// an agent, as an in-process caller may pass, leaves the record as it was.
func (s PushSource) stamp(record *storage.GatewayMemory) {
	if s.AgentID == nil {
		return
	}
	record.SourceAgentID, record.SourceHostname = s.AgentID, s.Hostname
	record.SourceClient, record.SourceClientVersion = s.ClientID, s.ClientVersion
}

type PushItem struct {
	LocalMemoryID   *string         `json:"local_memory_id"`
	ClientID        *string         `json:"client_id"`
	GatewayMemoryID *string         `json:"gateway_memory_id"`
	BaseRevision    *int64          `json:"base_gateway_revision"`
	ProjectIdent    *string         `json:"project_ident"`
	Scope           *string         `json:"scope"`
	Content         *string         `json:"content"`
	MemoryType      *string         `json:"memory_type"`
	Type            *string         `json:"type"`
	Tags            *[]string       `json:"tags"`
	ContentHash     *string         `json:"content_hash"`
	ConceptHash     *string         `json:"concept_hash"`
	OKF             json.RawMessage `json:"okf"`
	ClientCreatedAt *int64          `json:"created_at"`
	ClientUpdatedAt *int64          `json:"updated_at"`
	Provenance      json.RawMessage `json:"provenance"`
	Tombstone       json.RawMessage `json:"tombstone"`
	Deleted         bool            `json:"deleted"`
}

func (item PushItem) memoryType() *string {
	if item.MemoryType != nil {
		return item.MemoryType
	}
	return item.Type
}

func (item PushItem) okfPresent() bool {
	return len(item.OKF) != 0 && !strings.EqualFold(strings.TrimSpace(string(item.OKF)), "null")
}

func memoryOKFMatches(item PushItem, record storage.GatewayMemory) bool {
	if !item.okfPresent() {
		return true
	}
	if len(record.OKF) == 0 {
		return false
	}
	decode := func(raw []byte) (any, error) {
		decoder := json.NewDecoder(strings.NewReader(string(raw)))
		decoder.UseNumber()
		var value any
		err := decoder.Decode(&value)
		return value, err
	}
	want, err := decode(item.OKF)
	if err != nil {
		return false
	}
	have, err := decode(record.OKF)
	return err == nil && reflect.DeepEqual(want, have)
}

func (item *PushItem) tombstoneRequested() bool {
	if item.Deleted {
		return true
	}
	var flag bool
	if json.Unmarshal(item.Tombstone, &flag) == nil && flag {
		return true
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(item.Tombstone, &object) == nil && object != nil {
		var deleted bool
		if raw, ok := object["deleted"]; ok && json.Unmarshal(raw, &deleted) == nil {
			return deleted
		}
		return true
	}
	return false
}

type PushConflict struct {
	GatewayMemoryID      string `json:"gateway_memory_id"`
	BaseGatewayRevision  *int64 `json:"base_gateway_revision"`
	RemoteServerRevision int64  `json:"remote_server_revision"`
	RemoteContentHash    string `json:"remote_content_hash"`
	RemoteUpdatedAt      int64  `json:"remote_updated_at"`
	Reason               string `json:"reason"`
}

type PushResult struct {
	Action          string        `json:"action"`
	LocalMemoryID   *string       `json:"local_memory_id,omitempty"`
	ClientID        *string       `json:"client_id,omitempty"`
	GatewayMemoryID *string       `json:"gateway_memory_id,omitempty"`
	ServerRevision  *int64        `json:"server_revision,omitempty"`
	ContentHash     *string       `json:"content_hash,omitempty"`
	Conflict        *PushConflict `json:"conflict,omitempty"`
	Error           *string       `json:"error,omitempty"`
}

type PushResponse struct {
	ProjectIdent   string       `json:"project_ident"`
	ServerRevision int64        `json:"server_revision"`
	Results        []PushResult `json:"results"`
}

func cleanMemoryString(value *string) *string {
	if value == nil {
		return nil
	}
	clean := strings.TrimSpace(*value)
	if clean == "" {
		return nil
	}
	return &clean
}

func gatewayMemoryNow() int64 { return time.Now().UnixMilli() }

func memoryHash(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func normalizedGatewayMemoryType(value string, global bool) (string, error) {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		return "", fmt.Errorf("memory_type is required")
	}
	if value == "working_context" {
		return "", fmt.Errorf("working_context memories are never synced to the gateway")
	}
	reservedGlobalType := value == "global" || value == "preference" || value == "user_preference"
	if reservedGlobalType && !global {
		return "", fmt.Errorf("only project-scoped durable memories may be pushed")
	}
	if global && !reservedGlobalType && value != "user" && value != "feedback" && value != "project" && value != "reference" {
		return "", fmt.Errorf("unsupported global memory type %q", value)
	}
	return value, nil
}

func pushResult(action string, item PushItem, clientID *string) PushResult {
	return PushResult{Action: action, LocalMemoryID: cleanMemoryString(item.LocalMemoryID), ClientID: clientID, GatewayMemoryID: cleanMemoryString(item.GatewayMemoryID)}
}

func rejectedMemoryPush(item PushItem, clientID *string, message string) PushResult {
	result := pushResult("rejected", item, clientID)
	result.Error = &message
	return result
}

// Push applies a durable-memory batch atomically, including client links and
// revisions. Validation and conflict decisions precede the storage CRUD calls.
func Push(ctx context.Context, s *storage.Store, projectIdent string, source PushSource, items []PushItem) (*PushResponse, error) {
	projectIdent = projectid.NormalizeIdent(projectIdent)
	if len(items) > PushBatchLimit {
		return nil, fmt.Errorf("memory push batch exceeds %d records", PushBatchLimit)
	}
	var response *PushResponse
	err := s.WithGatewayMemoryTx(ctx, func(tx *storage.GatewayMemoryTx) error {
		global := projectIdent == GlobalScopeIdent
		if global {
			if err := tx.InsertProjectIfMissing(ctx, storage.Project{Ident: projectIdent, ChannelName: projectIdent, RoomID: projectIdent, Kind: "adhoc", CreatedAt: gatewayMemoryNow()}); err != nil {
				return err
			}
		} else {
			exists, err := tx.ProjectExists(ctx, projectIdent)
			if err != nil {
				return err
			}
			if !exists {
				rejected := rejectMissingGatewayMemoryProject(projectIdent, source, items)
				response = &rejected
				return nil
			}
		}
		response = &PushResponse{ProjectIdent: projectIdent, Results: make([]PushResult, 0, len(items))}
		for _, item := range items {
			result, err := pushGatewayMemoryItem(ctx, tx, projectIdent, source, item, global)
			if err != nil {
				return err
			}
			response.Results = append(response.Results, result)
		}
		var err error
		response.ServerRevision, err = tx.Revision(ctx, projectIdent)
		return err
	})
	if err != nil {
		return nil, err
	}
	return response, nil
}

func rejectMissingGatewayMemoryProject(project string, source PushSource, items []PushItem) PushResponse {
	message := fmt.Sprintf("project '%s' not found on gateway", project)
	response := PushResponse{ProjectIdent: project, Results: make([]PushResult, 0, len(items))}
	for _, item := range items {
		clientID := cleanMemoryString(item.ClientID)
		if clientID == nil {
			clientID = cleanMemoryString(source.ClientID)
		}
		response.Results = append(response.Results, rejectedMemoryPush(item, clientID, message))
	}
	return response
}

func pushGatewayMemoryItem(ctx context.Context, tx *storage.GatewayMemoryTx, project string, source PushSource, item PushItem, global bool) (PushResult, error) {
	var err error
	clientID := cleanMemoryString(item.ClientID)
	if clientID == nil {
		clientID = cleanMemoryString(source.ClientID)
	}
	localID, gatewayID := cleanMemoryString(item.LocalMemoryID), cleanMemoryString(item.GatewayMemoryID)
	reject := func(message string) (PushResult, error) {
		return rejectedMemoryPush(item, clientID, message), nil
	}
	if item.Scope != nil {
		scope := strings.ToLower(strings.TrimSpace(*item.Scope))
		if scope != "" && ((global && scope != "global") || (!global && scope != "project")) {
			return reject(map[bool]string{true: "only global-scoped durable memories may be pushed under __global__", false: "only project-scoped durable memories may be pushed"}[global])
		}
	}
	if itemProject := cleanMemoryString(item.ProjectIdent); itemProject != nil && projectid.NormalizeIdent(*itemProject) != project {
		return reject(fmt.Sprintf("memory project_ident '%s' does not match route project '%s'", projectid.NormalizeIdent(*itemProject), project))
	}
	if err := validateGatewayMemoryOKF(item); err != nil {
		return reject(err.Error())
	}
	var record storage.GatewayMemory
	exists := false
	if gatewayID != nil {
		record, exists, err = tx.Memory(ctx, project, *gatewayID)
		if err != nil {
			return PushResult{}, err
		}
		if !exists {
			if item.tombstoneRequested() {
				revision, err := tx.Revision(ctx, project)
				if err != nil {
					return PushResult{}, err
				}
				hash := cleanMemoryString(item.ContentHash)
				result := pushResult("tombstoned", item, clientID)
				result.ServerRevision = &revision
				result.ContentHash = hash
				return result, nil
			}
			return reject("gateway_memory_id was not found for this project")
		}
	} else if clientID != nil && localID != nil {
		linkedID, lookupErr := tx.LinkedMemoryID(ctx, project, *clientID, *localID)
		if lookupErr != nil {
			return PushResult{}, lookupErr
		}
		if linkedID != "" {
			record, exists, err = tx.Memory(ctx, project, linkedID)
		}
		if err != nil {
			return PushResult{}, err
		}
	}
	if !exists && gatewayID == nil && item.BaseRevision != nil && *item.BaseRevision != 0 {
		return reject("base revision requires an existing client link")
	}
	if item.tombstoneRequested() {
		if !exists {
			return reject("tombstone push requires gateway_memory_id or an existing client link")
		}
		if item.BaseRevision != nil && *item.BaseRevision != record.ServerRevision {
			return memoryConflictResult(item, clientID, record), nil
		}
		record, err = tombstoneGatewayMemory(ctx, tx, project, record, source, clientID, localID)
		if err != nil {
			return PushResult{}, err
		}
		return gatewayMemoryResult("tombstoned", item, clientID, record), nil
	}
	if item.Content == nil {
		return reject("content is required for memory push")
	}
	content := *item.Content
	hash := memoryHash(content)
	if supplied := cleanMemoryString(item.ContentHash); supplied != nil && *supplied != hash {
		return reject("content_hash does not match content")
	}
	if exists {
		matches := (item.ConceptHash == nil || (record.ConceptHash != nil && *item.ConceptHash == *record.ConceptHash)) && memoryOKFMatches(item, record)
		if item.BaseRevision != nil && *item.BaseRevision != record.ServerRevision {
			if record.ContentHash == hash && record.TombstonedAt == nil && matches {
				if err := upsertGatewayMemoryLink(ctx, tx, project, clientID, localID, record.ID); err != nil {
					return PushResult{}, err
				}
				return gatewayMemoryResult("linked", item, clientID, record), nil
			}
			return memoryConflictResult(item, clientID, record), nil
		} else if item.BaseRevision == nil && (record.ContentHash != hash || record.TombstonedAt != nil || !matches) {
			return memoryConflictResult(item, clientID, record), nil
		}
		typ := record.MemoryType
		if memoryType := item.memoryType(); memoryType != nil {
			typ, err = normalizedGatewayMemoryType(*memoryType, global)
			if err != nil {
				return reject(err.Error())
			}
		}
		tags := record.Tags
		if item.Tags != nil {
			tags = cleanGatewayMemoryTags(*item.Tags)
		}
		oldTags, _ := json.Marshal(record.Tags)
		newTags, _ := json.Marshal(tags)
		if record.ContentHash == hash && record.MemoryType == typ && matches && string(oldTags) == string(newTags) && record.TombstonedAt == nil {
			if err := upsertGatewayMemoryLink(ctx, tx, project, clientID, localID, record.ID); err != nil {
				return PushResult{}, err
			}
			return gatewayMemoryResult("linked", item, clientID, record), nil
		}
		record, err = updateGatewayMemory(ctx, tx, project, record, item, source, clientID, localID, content, typ, tags, hash)
		if err != nil {
			return PushResult{}, err
		}
		return gatewayMemoryResult("updated", item, clientID, record), nil
	}
	var duplicate storage.GatewayMemory
	duplicate, exists, err = tx.ActiveMemoryByHash(ctx, project, hash)
	if err != nil {
		return PushResult{}, err
	}
	if exists {
		matches := (item.ConceptHash == nil || (duplicate.ConceptHash != nil && *item.ConceptHash == *duplicate.ConceptHash)) && memoryOKFMatches(item, duplicate)
		if !matches {
			return memoryConflictResult(item, clientID, duplicate), nil
		}
		if err := upsertGatewayMemoryLink(ctx, tx, project, clientID, localID, duplicate.ID); err != nil {
			return PushResult{}, err
		}
		return gatewayMemoryResult("linked", item, clientID, duplicate), nil
	}
	memoryType := item.memoryType()
	if memoryType == nil {
		return reject("memory_type is required")
	}
	typ, err := normalizedGatewayMemoryType(*memoryType, global)
	if err != nil {
		return reject(err.Error())
	}
	tags := []string{}
	if item.Tags != nil {
		tags = cleanGatewayMemoryTags(*item.Tags)
	}
	record, err = createGatewayMemory(ctx, tx, project, item, source, clientID, localID, content, typ, tags, hash)
	if err != nil {
		return PushResult{}, err
	}
	return gatewayMemoryResult("created", item, clientID, record), nil
}

func validateGatewayMemoryOKF(item PushItem) error {
	if item.ConceptHash != nil && !validMemoryHash(*item.ConceptHash) {
		return fmt.Errorf("concept_hash must be a lowercase SHA-256 hex digest")
	}
	if !item.okfPresent() {
		return nil
	}
	decoder := json.NewDecoder(strings.NewReader(string(item.OKF)))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return fmt.Errorf("invalid OKF memory envelope")
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return fmt.Errorf("invalid OKF memory envelope")
	}
	nodes := 0
	var visit func(any, int) error
	visit = func(current any, depth int) error {
		nodes++
		if depth > OKFMaxDepth || nodes > OKFMaxNodes {
			return fmt.Errorf("okf exceeds nesting or node limit")
		}
		switch v := current.(type) {
		case map[string]any:
			for key, child := range v {
				if strings.ContainsRune(key, '\x00') {
					return fmt.Errorf("okf keys must not contain NUL")
				}
				if err := visit(child, depth+1); err != nil {
					return err
				}
			}
		case []any:
			for _, child := range v {
				if err := visit(child, depth+1); err != nil {
					return err
				}
			}
		case string:
			if strings.ContainsRune(v, '\x00') {
				return fmt.Errorf("okf strings must not contain NUL")
			}
		}
		return nil
	}
	if err := visit(value, 1); err != nil {
		return err
	}
	if len(item.OKF) > OKFMaxEnvelopeBytes {
		return fmt.Errorf("okf exceeds envelope byte limit")
	}
	object, ok := value.(map[string]any)
	if !ok {
		return fmt.Errorf("okf must be an object")
	}
	version, ok := object["version"].(json.Number)
	versionValue, versionErr := strconv.ParseUint(string(version), 10, 64)
	if !ok || versionErr != nil || versionValue != 1 {
		return fmt.Errorf("unsupported okf version; expected 1")
	}
	format, _ := object["format"].(string)
	if format != "okf-markdown" {
		return fmt.Errorf("unsupported okf format; expected okf-markdown")
	}
	revision, ok := object["revision"].(json.Number)
	revisionValue, revisionErr := strconv.ParseUint(string(revision), 10, 64)
	if !ok || revisionErr != nil || revisionValue == 0 {
		return fmt.Errorf("okf revision must be a positive integer")
	}
	semanticHash, _ := object["semantic_hash"].(string)
	if !validMemoryHash(semanticHash) {
		return fmt.Errorf("okf semantic_hash must be a lowercase SHA-256 hex digest")
	}
	if item.ConceptHash != nil && *item.ConceptHash != semanticHash {
		return fmt.Errorf("concept_hash does not match okf.semantic_hash")
	}
	document, ok := object["document"].(string)
	if !ok {
		return fmt.Errorf("okf document must be a string")
	}
	if len(document) > OKFMaxDocumentBytes {
		return fmt.Errorf("okf document exceeds byte limit")
	}
	// Search parses every ranked document, so one it cannot parse must never be stored.
	if _, err := semanticParseConcept(document); err != nil {
		return fmt.Errorf("invalid okf document: %w", err)
	}
	return nil
}

func validMemoryHash(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, r := range value {
		if !(r >= '0' && r <= '9') && !(r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

func nextGatewayMemoryRevision(ctx context.Context, tx *storage.GatewayMemoryTx, project string) (int64, error) {
	revision, err := tx.Revision(ctx, project)
	if err != nil {
		return 0, err
	}
	if revision == math.MaxInt64 {
		return 0, fmt.Errorf("memory scope revision exhausted")
	}
	return revision + 1, nil
}
func cleanGatewayMemoryTags(tags []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, tag := range tags {
		tag = strings.TrimSpace(tag)
		if tag != "" && !seen[tag] {
			seen[tag] = true
			out = append(out, tag)
		}
	}
	return out
}
func upsertGatewayMemoryLink(ctx context.Context, tx *storage.GatewayMemoryTx, project string, client, local *string, gatewayID string) error {
	if client == nil || local == nil {
		return nil
	}
	return tx.SaveLink(ctx, project, *client, *local, gatewayID, gatewayMemoryNow())
}
func gatewayMemoryResult(action string, item PushItem, client *string, record storage.GatewayMemory) PushResult {
	revision, hash, id := record.ServerRevision, record.ContentHash, record.ID
	return PushResult{Action: action, LocalMemoryID: cleanMemoryString(item.LocalMemoryID), ClientID: client, GatewayMemoryID: &id, ServerRevision: &revision, ContentHash: &hash}
}
func memoryConflictResult(item PushItem, client *string, record storage.GatewayMemory) PushResult {
	result := gatewayMemoryResult("conflict", item, client, record)
	result.Conflict = &PushConflict{GatewayMemoryID: record.ID, BaseGatewayRevision: item.BaseRevision, RemoteServerRevision: record.ServerRevision, RemoteContentHash: record.ContentHash, RemoteUpdatedAt: record.UpdatedAt, Reason: "remote revision moved since base"}
	return result
}

func createGatewayMemory(ctx context.Context, tx *storage.GatewayMemoryTx, project string, item PushItem, source PushSource, client, local *string, content, typ string, tags []string, hash string) (storage.GatewayMemory, error) {
	revision, err := nextGatewayMemoryRevision(ctx, tx, project)
	if err != nil {
		return storage.GatewayMemory{}, err
	}
	now := gatewayMemoryNow()
	record := storage.GatewayMemory{ID: uuid.NewString(), ProjectIdent: project, ServerRevision: revision, Content: content, MemoryType: typ, Tags: tags, ContentHash: hash, ConceptHash: item.ConceptHash, SourceAgentID: source.AgentID, SourceHostname: source.Hostname, SourceClient: client, SourceClientVersion: source.ClientVersion, ClientCreatedAt: item.ClientCreatedAt, ClientUpdatedAt: item.ClientUpdatedAt, CreatedAt: now, UpdatedAt: now}
	if item.okfPresent() {
		record.OKF = item.OKF
	}
	if len(item.Provenance) > 0 {
		record.Provenance = item.Provenance
	}
	if err := tx.InsertMemory(ctx, record); err != nil {
		return storage.GatewayMemory{}, err
	}
	// A pushed record may have been used before it reached this gateway.
	if err := tx.InitializeMemoryAccess(ctx, project, record.ID, false); err != nil {
		return storage.GatewayMemory{}, err
	}
	if err := upsertGatewayMemoryLink(ctx, tx, project, client, local, record.ID); err != nil {
		return storage.GatewayMemory{}, err
	}
	return record, nil
}
func updateGatewayMemory(ctx context.Context, tx *storage.GatewayMemoryTx, project string, record storage.GatewayMemory, item PushItem, source PushSource, client, local *string, content, typ string, tags []string, hash string) (storage.GatewayMemory, error) {
	revision, err := nextGatewayMemoryRevision(ctx, tx, project)
	if err != nil {
		return storage.GatewayMemory{}, err
	}
	concept := item.ConceptHash
	if concept == nil && hash == record.ContentHash && !item.okfPresent() {
		concept = record.ConceptHash
	}
	var okf json.RawMessage
	if item.okfPresent() {
		okf = item.OKF
	} else if hash == record.ContentHash && item.ConceptHash == nil && len(record.OKF) > 0 {
		okf = record.OKF
	}
	created := item.ClientCreatedAt
	if created == nil {
		created = record.ClientCreatedAt
	}
	record.ServerRevision = revision
	record.Content = content
	record.MemoryType = typ
	record.Tags = tags
	record.ContentHash = hash
	record.ConceptHash = concept
	record.OKF = okf
	record.SourceAgentID = source.AgentID
	record.SourceHostname = source.Hostname
	record.SourceClient = client
	record.SourceClientVersion = source.ClientVersion
	record.Provenance = nil
	if len(item.Provenance) > 0 {
		record.Provenance = item.Provenance
	}
	record.ClientCreatedAt = created
	record.ClientUpdatedAt = item.ClientUpdatedAt
	record.UpdatedAt = gatewayMemoryNow()
	record.TombstonedAt = nil
	record.Tombstone = false
	if record.Provenance != nil {
		cleaned, err := scrubStaleImportBodies(gatewayMemoryProvenance(record.Provenance), revision, false)
		if err != nil {
			return storage.GatewayMemory{}, err
		}
		record.Provenance = cleaned
	}
	if err := tx.UpdateMemory(ctx, record); err != nil {
		return storage.GatewayMemory{}, err
	}
	if err := tx.InvalidateMemorySearch(ctx, record.ID); err != nil {
		return storage.GatewayMemory{}, err
	}
	if err := upsertGatewayMemoryLink(ctx, tx, project, client, local, record.ID); err != nil {
		return storage.GatewayMemory{}, err
	}
	return record, nil
}
func tombstoneGatewayMemory(ctx context.Context, tx *storage.GatewayMemoryTx, project string, record storage.GatewayMemory, source PushSource, client, local *string) (storage.GatewayMemory, error) {
	revision, err := nextGatewayMemoryRevision(ctx, tx, project)
	if err != nil {
		return storage.GatewayMemory{}, err
	}
	now := gatewayMemoryNow()
	record.ServerRevision = revision
	record.SourceAgentID = source.AgentID
	record.SourceHostname = source.Hostname
	record.SourceClient = client
	record.SourceClientVersion = source.ClientVersion
	record.UpdatedAt = now
	record.TombstonedAt = &now
	record.Tombstone = true
	if err := tx.DeleteMemory(ctx, project, record.ID, revision); err != nil {
		return storage.GatewayMemory{}, err
	}
	return record, nil
}
