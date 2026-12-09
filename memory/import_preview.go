package memory

import "sort"

// LegacyImportPreview describes intended identities without including memory content.
type LegacyImportPreview struct {
	SourceSHA256 string                     `json:"source_sha256"`
	Count        int                        `json:"count"`
	ExcludedIDs  []string                   `json:"excluded_ids,omitempty"`
	Scopes       []LegacyImportScopePreview `json:"scopes"`
}

type LegacyImportScopePreview struct {
	ProjectIdent string                      `json:"project_ident"`
	Count        int                         `json:"count"`
	Records      []LegacyImportRecordPreview `json:"records"`
}

type LegacyImportRecordPreview struct {
	LegacyID     string  `json:"legacy_id"`
	Mode         string  `json:"mode"`
	GatewayID    *string `json:"gateway_id,omitempty"`
	BaseRevision *int64  `json:"base_revision,omitempty"`
}

// PreviewLegacyMemory summarizes the plan, not the current destination state.
func PreviewLegacyMemory(source *LegacyMemorySource, plan []LegacyImportBatch) LegacyImportPreview {
	preview := LegacyImportPreview{Scopes: []LegacyImportScopePreview{}}
	if source != nil {
		preview.SourceSHA256 = source.SHA256
	}
	byScope := map[string][]LegacyImportRecordPreview{}
	planned := map[string]bool{}
	for _, batch := range plan {
		for _, item := range batch.Request.Memories {
			planned[item.LegacyID] = true
			record := LegacyImportRecordPreview{LegacyID: item.LegacyID, Mode: "preserve_id"}
			if item.GatewayID != nil {
				record.Mode, record.GatewayID, record.BaseRevision = "explicit_mapping", item.GatewayID, item.BaseRevision
			}
			byScope[batch.ProjectIdent] = append(byScope[batch.ProjectIdent], record)
			preview.Count++
		}
	}
	if source != nil {
		for id := range source.Memories {
			if !planned[id] {
				preview.ExcludedIDs = append(preview.ExcludedIDs, id)
			}
		}
		sort.Strings(preview.ExcludedIDs)
	}
	keys := make([]string, 0, len(byScope))
	for key := range byScope {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		records := byScope[key]
		sort.SliceStable(records, func(i, j int) bool { return records[i].LegacyID < records[j].LegacyID })
		preview.Scopes = append(preview.Scopes, LegacyImportScopePreview{ProjectIdent: key, Count: len(records), Records: records})
	}
	return preview
}
