package tools

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/nitecon/amux/storage"
)

const knowledgeGitAttributes = "* -text\n"

// KnowledgeGitImport identifies an explicit source namespace and project,
// destination project, existing checkout and importer-owned relative directory.
type KnowledgeGitImport struct {
	SourceNamespace    string `json:"source_namespace"`
	SourceProject      string `json:"source_project"`
	DestinationProject string `json:"destination_project"`
	Checkout           string `json:"checkout"`
	Directory          string `json:"directory"`
}

type knowledgeGitMarker struct {
	SourceNamespace    string         `json:"source_namespace"`
	SourceProject      string         `json:"source_project"`
	DestinationProject string         `json:"destination_project"`
	SourceSHA256       string         `json:"source_sha256"`
	Excluded           map[string]int `json:"excluded"`
	Step               int            `json:"step"`
	Total              int            `json:"total"`
	Complete           bool           `json:"complete"`
}
type knowledgeGitCell struct {
	Type  string `json:"type"`
	Value any    `json:"value"`
}
type knowledgeGitTable struct {
	Columns []string             `json:"columns"`
	Rows    [][]knowledgeGitCell `json:"rows"`
}
type knowledgeGitResource struct {
	ActiveVersion *int64                       `json:"active_version_id"`
	Tables        map[string]knowledgeGitTable `json:"tables"`
	References    map[string]string            `json:"references"`
}
type knowledgeGitStep struct {
	id      int64
	version *int64
}

func knowledgeJSON(value any) ([]byte, error) {
	data, err := json.MarshalIndent(value, "", "  ")
	return append(data, '\n'), err
}

func gitLiteralPathspecEnv() []string {
	env := os.Environ()
	for i, value := range env {
		if strings.HasPrefix(value, "GIT_LITERAL_PATHSPECS=") {
			env = append(env[:i], env[i+1:]...)
			break
		}
	}
	return append(env, "GIT_LITERAL_PATHSPECS=1")
}

func knowledgeRow(table storage.SQLiteTable, row []any) ([]knowledgeGitCell, error) {
	cells := make([]knowledgeGitCell, len(row))
	for i, value := range row {
		switch v := value.(type) {
		case nil:
			cells[i] = knowledgeGitCell{Type: "null"}
		case int64:
			cells[i] = knowledgeGitCell{Type: "integer", Value: v}
		case float64:
			cells[i] = knowledgeGitCell{Type: "real", Value: v}
		case string:
			cells[i] = knowledgeGitCell{Type: "text", Value: v}
		case []byte:
			cells[i] = knowledgeGitCell{Type: "blob", Value: hex.EncodeToString(v)}
		default:
			return nil, fmt.Errorf("unsupported SQLite value in %v", table.Columns)
		}
	}
	return cells, nil
}

func knowledgeColumn(table storage.SQLiteTable, name string) int {
	for i, col := range table.Columns {
		if col == name {
			return i
		}
	}
	return -1
}

// checkKnowledgeGitIgnore checks literal checkout-relative paths using the
// caller's read-only git command and its intended environment.
func checkKnowledgeGitIgnore(ctx context.Context, command *exec.Cmd, paths []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(paths) == 0 {
		return nil
	}
	var input bytes.Buffer
	for _, path := range paths {
		input.WriteString(path)
		input.WriteByte(0)
	}
	command.Stdin = &input
	if err := command.Run(); err == nil {
		return errors.New("a knowledge import file is Git-ignored")
	} else {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			return fmt.Errorf("check knowledge file ignore: %w", err)
		}
	}
	return nil
}

type knowledgeImportRepository interface {
	run(context.Context, string, ...string) ([]byte, error)
	checkDestination(context.Context, string, string) error
	checkPaths(context.Context, string, []string) error
}

type nativeKnowledgeImportRepository struct{}

func (nativeKnowledgeImportRepository) run(ctx context.Context, checkout string, args ...string) ([]byte, error) {
	command := exec.CommandContext(ctx, "git", append([]string{"-C", checkout}, args...)...)
	command.Env = gitLiteralPathspecEnv()
	output, err := command.CombinedOutput()
	if err != nil {
		return output, fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(string(output)))
	}
	return output, nil
}

func (nativeKnowledgeImportRepository) checkDestination(ctx context.Context, checkout, manifest string) error {
	check := exec.CommandContext(ctx, "git", "-C", checkout, "check-ignore", "-q", "--", manifest)
	if err := check.Run(); err == nil {
		return errors.New("knowledge destination is Git-ignored")
	} else {
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			return fmt.Errorf("check Git ignore: %w", err)
		}
	}
	return nil
}

func (nativeKnowledgeImportRepository) checkPaths(ctx context.Context, checkout string, paths []string) error {
	command := exec.CommandContext(ctx, "git", "-C", checkout, "check-ignore", "--no-index", "-q", "--stdin", "-z")
	return checkKnowledgeGitIgnore(ctx, command, paths)
}

// ImportKnowledgeGit replays a selected source project's versions as commits.
// It never pushes, resets or overwrites a dirty or mismatching checkout. An
// interrupted committed import resumes only after its exact files are verified.
func ImportKnowledgeGit(ctx context.Context, source KnowledgeSource, options KnowledgeGitImport) error {
	return importKnowledgeGit(ctx, source, options, nativeKnowledgeImportRepository{})
}

func importKnowledgeGit(ctx context.Context, source KnowledgeSource, options KnowledgeGitImport, git knowledgeImportRepository) error {
	for _, name := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES"} {
		if os.Getenv(name) != "" {
			return fmt.Errorf("%s must be unset for an explicit checkout import", name)
		}
	}
	if err := validateKnowledgeGitOptions(source, options); err != nil {
		return err
	}
	options.Directory = filepath.FromSlash(options.Directory)
	checkout, err := filepath.Abs(options.Checkout)
	if err != nil {
		return err
	}
	checkout, err = filepath.EvalSymlinks(checkout)
	if err != nil {
		return err
	}
	run := func(args ...string) ([]byte, error) {
		return git.run(ctx, checkout, args...)
	}
	top, err := run("rev-parse", "--show-toplevel")
	if err != nil {
		return err
	}
	topPath, err := filepath.EvalSymlinks(strings.TrimSpace(string(top)))
	if err != nil || topPath != checkout {
		return errors.New("checkout must be the Git worktree root")
	}
	status, err := run("status", "--porcelain=v1", "-z", "--untracked-files=all")
	if err != nil {
		return err
	}
	if len(status) != 0 {
		return errors.New("Git checkout is not clean; preserve and reconcile existing changes before import")
	}
	for current := checkout; ; {
		rel, err := filepath.Rel(checkout, current)
		if err != nil {
			return err
		}
		if rel == options.Directory {
			break
		}
		parts := strings.Split(options.Directory, string(filepath.Separator))
		depth := 0
		if rel != "." {
			depth = len(strings.Split(rel, string(filepath.Separator)))
		}
		if depth >= len(parts) {
			break
		}
		current = filepath.Join(current, parts[depth])
		info, statErr := os.Lstat(current)
		if errors.Is(statErr, os.ErrNotExist) {
			break
		}
		if statErr != nil {
			return statErr
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return errors.New("knowledge destination contains a symlink or non-directory")
		}
	}
	if err := git.checkDestination(ctx, checkout, filepath.Join(options.Directory, "manifest.json")); err != nil {
		return err
	}
	excluded := map[string]int{"derived_code": 0, "local_derived": 0, "external_reference": 0}
	files, steps, err := knowledgeGitPlan(source, options.SourceProject, excluded)
	if err != nil {
		return err
	}
	ignorePaths := []string{filepath.Join(options.Directory, "manifest.json"), filepath.Join(options.Directory, ".gitattributes")}
	for _, fileSet := range files {
		for name := range fileSet {
			ignorePaths = append(ignorePaths, filepath.Join(options.Directory, name))
		}
	}
	if err := git.checkPaths(ctx, checkout, ignorePaths); err != nil {
		return err
	}
	marker := knowledgeGitMarker{SourceNamespace: options.SourceNamespace, SourceProject: options.SourceProject, DestinationProject: options.DestinationProject, SourceSHA256: source.SHA256, Excluded: excluded, Total: len(steps) + 1}
	manifestPath := filepath.Join(options.Directory, "manifest.json")
	start := 0
	if data, err := storage.ReadKnowledgeImportFile(checkout, manifestPath); err == nil {
		var prior knowledgeGitMarker
		if json.Unmarshal(data, &prior) != nil || prior.SourceNamespace != marker.SourceNamespace || prior.SourceProject != marker.SourceProject || prior.DestinationProject != marker.DestinationProject || prior.SourceSHA256 != marker.SourceSHA256 || prior.Total != marker.Total || prior.Step < 0 || prior.Step > marker.Total || prior.Complete != (prior.Step == marker.Total) {
			return errors.New("existing knowledge import marker conflicts with requested source")
		}
		start = prior.Step
		if err := verifyKnowledgeImport(checkout, options.Directory, marker, prior, files, steps); err != nil {
			return err
		}
		if prior.Complete {
			return nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	} else if _, err := os.Lstat(filepath.Join(checkout, options.Directory)); err == nil {
		return errors.New("knowledge destination already exists without an import marker")
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for step := start + 1; step <= marker.Total; step++ {
		marker.Step, marker.Complete = step, step == marker.Total
		if step == 1 {
			if err := storage.WriteKnowledgeImportFile(checkout, filepath.Join(options.Directory, ".gitattributes"), []byte(knowledgeGitAttributes)); err != nil {
				return fmt.Errorf("knowledge import interrupted: %w", err)
			}
		}
		if step > 0 && step <= len(steps) {
			state := steps[step-1]
			for relative, content := range files[state] {
				name := filepath.Join(options.Directory, relative)
				if content == nil {
					if err := storage.RemoveKnowledgeImportFile(checkout, name); err != nil && !errors.Is(err, os.ErrNotExist) {
						return fmt.Errorf("knowledge import interrupted: %w", err)
					}
				} else if err := storage.WriteKnowledgeImportFile(checkout, name, content); err != nil {
					return fmt.Errorf("knowledge import interrupted: %w", err)
				}
			}
		}
		data, err := knowledgeJSON(marker)
		if err != nil {
			return err
		}
		if err := storage.WriteKnowledgeImportFile(checkout, manifestPath, data); err != nil {
			return fmt.Errorf("knowledge import interrupted: %w", err)
		}
		if err := verifyKnowledgeImport(checkout, options.Directory, marker, marker, files, steps); err != nil {
			return fmt.Errorf("knowledge import interrupted; reconcile checkout before retry: %w", err)
		}
		changed, err := run("status", "--porcelain=v1", "-z", "--untracked-files=all")
		if err != nil {
			return err
		}
		for _, record := range bytes.Split(changed, []byte{0}) {
			if len(record) == 0 {
				continue
			}
			if len(record) < 4 || bytes.ContainsAny(record[:2], "RC") {
				return errors.New("knowledge import interrupted by unexpected Git changes")
			}
			name := filepath.FromSlash(string(record[3:]))
			if !strings.HasPrefix(name, options.Directory+string(filepath.Separator)) {
				return errors.New("knowledge import interrupted by changes outside its destination")
			}
		}
		if _, err := run("add", "--", options.Directory); err != nil {
			return fmt.Errorf("knowledge import interrupted; reconcile checkout before retry: %w", err)
		}
		if _, err := run("commit", "--quiet", "-m", "Import knowledge snapshot", "--", options.Directory); err != nil {
			return fmt.Errorf("knowledge import interrupted; reconcile checkout before retry: %w", err)
		}
		if err := verifyKnowledgeImport(checkout, options.Directory, marker, marker, files, steps); err != nil {
			return fmt.Errorf("knowledge import commit changed its files: %w", err)
		}
		committed, err := run("status", "--porcelain=v1", "-z", "--untracked-files=all")
		if err != nil {
			return err
		}
		if len(committed) != 0 {
			return errors.New("knowledge import commit left unexpected Git changes")
		}
	}
	return nil
}

func knowledgeGitPlan(source KnowledgeSource, project string, excluded map[string]int) (map[knowledgeGitStep]map[string][]byte, []knowledgeGitStep, error) {
	resources, ok := source.Tables["resources"]
	if !ok {
		return nil, nil, errors.New("knowledge source has no resources table")
	}
	versions, ok := source.Tables["resource_versions"]
	if !ok {
		return nil, nil, errors.New("knowledge source has no versions table")
	}
	rid, projectCol := knowledgeColumn(resources, "id"), knowledgeColumn(resources, "project_id")
	namespaceCol, originCol, authorityCol, uriCol := knowledgeColumn(resources, "namespace"), knowledgeColumn(resources, "origin_kind"), knowledgeColumn(resources, "authority"), knowledgeColumn(resources, "canonical_uri")
	originIDCol := knowledgeColumn(resources, "origin_id")
	currentCol := knowledgeColumn(resources, "current_version_id")
	vid, owner, indexed, body := knowledgeColumn(versions, "id"), knowledgeColumn(versions, "resource_id"), knowledgeColumn(versions, "indexed_at"), knowledgeColumn(versions, "body")
	if rid < 0 || projectCol < 0 || namespaceCol < 0 || originCol < 0 || originIDCol < 0 || authorityCol < 0 || uriCol < 0 || currentCol < 0 || vid < 0 || owner < 0 || indexed < 0 || body < 0 {
		return nil, nil, errors.New("knowledge source schema is incomplete")
	}
	selected := map[int64][]any{}
	resourceURIs := map[int64]string{}
	for _, row := range resources.Rows {
		id, ok := row[rid].(int64)
		uri, valid := row[uriCol].(string)
		if !ok || !valid {
			return nil, nil, errors.New("invalid knowledge resource identity")
		}
		resourceURIs[id] = uri
		if row[projectCol] != project {
			continue
		}
		namespace, _ := row[namespaceCol].(string)
		origin, _ := row[originCol].(string)
		originID, _ := row[originIDCol].(string)
		authority, _ := row[authorityCol].(string)
		switch {
		case namespace == "file" && origin == "repository" && authority == "repository":
			excluded["derived_code"]++
		case namespace == "symbol" && origin == "local-derived" && authority == "derived":
			excluded["derived_code"]++
		case namespace == "external" && origin == "external" && authority == "derived":
			excluded["external_reference"]++
		case namespace == "okf" && origin == "local-derived" && authority == "derived" && originID == "okf-observe":
			selected[id] = row
		case namespace == "okf" && origin == "local-derived" && authority == "derived" && originID == "okf-synth":
			excluded["local_derived"]++
		case (namespace == "okf" || namespace == "docs" || namespace == "actor") && origin == "repository" && authority == "repository":
			selected[id] = row
		default:
			return nil, nil, fmt.Errorf("unsupported knowledge namespace/origin/authority: %q/%q/%q (origin_id %q)", namespace, origin, authority, originID)
		}
	}
	type entry struct {
		id, version, indexed int64
		row                  []any
	}
	var entries []entry
	byVersion := map[int64][]any{}
	for _, row := range versions.Rows {
		id, a := row[owner].(int64)
		version, b := row[vid].(int64)
		stamp, c := row[indexed].(int64)
		if !a || !b || !c {
			return nil, nil, errors.New("invalid knowledge version")
		}
		if _, ok := selected[id]; ok {
			entries = append(entries, entry{id, version, stamp, row})
			byVersion[version] = row
		}
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].indexed != entries[j].indexed {
			return entries[i].indexed < entries[j].indexed
		}
		return entries[i].version < entries[j].version
	})
	files := map[knowledgeGitStep]map[string][]byte{}
	steps := []knowledgeGitStep{}
	build := func(id int64, version *int64) (map[string][]byte, error) {
		data := knowledgeGitResource{ActiveVersion: version, Tables: map[string]knowledgeGitTable{}, References: map[string]string{}}
		for _, name := range []string{"resources", "resource_versions", "content_segments", "edges", "tags", "provenance", "verifications", "resource_aliases", "resource_access"} {
			table, ok := source.Tables[name]
			if !ok {
				return nil, fmt.Errorf("knowledge source lacks %s", name)
			}
			out := knowledgeGitTable{Columns: table.Columns, Rows: [][]knowledgeGitCell{}}
			column := "resource_id"
			switch name {
			case "resources", "resource_versions":
				column = "id"
			case "content_segments", "provenance", "verifications":
				column = "resource_version_id"
			case "edges":
				column = "source_version_id"
			}
			idx := knowledgeColumn(table, column)
			if idx < 0 {
				return nil, fmt.Errorf("knowledge source lacks %s.%s", name, column)
			}
			for _, row := range table.Rows {
				match := false
				switch name {
				case "resources":
					match = row[idx] == id
				case "resource_versions", "content_segments", "provenance", "verifications", "edges":
					match = version != nil && row[idx] == *version
				default:
					match = row[idx] == id
				}
				if match {
					if name == "edges" {
						for _, col := range []string{"src_resource_id", "dst_resource_id", "source_resource_id"} {
							ref, ok := row[knowledgeColumn(table, col)].(int64)
							if ok {
								if _, kept := selected[ref]; !kept {
									uri, found := resourceURIs[ref]
									if !found {
										return nil, errors.New("edge references missing resource")
									}
									data.References[fmt.Sprint(ref)] = uri
								}
							}
						}
					}
					cells, err := knowledgeRow(table, row)
					if err != nil {
						return nil, err
					}
					out.Rows = append(out.Rows, cells)
				}
			}
			data.Tables[name] = out
		}
		meta, err := knowledgeJSON(data)
		if err != nil {
			return nil, err
		}
		base := filepath.Join("resources", fmt.Sprint(id))
		out := map[string][]byte{filepath.Join(base, "current.json"): meta, filepath.Join(base, "body.md"): nil}
		if version != nil {
			row, found := byVersion[*version]
			if !found || row[owner] != id {
				return nil, errors.New("knowledge current version belongs to another resource")
			}
			switch value := row[body].(type) {
			case nil:
			case string:
				out[filepath.Join(base, "body.md")] = []byte(value)
			case []byte:
				out[filepath.Join(base, "body.md")] = append([]byte{}, value...)
			default:
				return nil, errors.New("unsupported knowledge body value")
			}
		}
		return out, nil
	}
	for _, entry := range entries {
		version := entry.version
		step := knowledgeGitStep{id: entry.id, version: &version}
		output, err := build(entry.id, &version)
		if err != nil {
			return nil, nil, err
		}
		files[step] = output
		steps = append(steps, step)
	}
	ids := make([]int64, 0, len(selected))
	for id := range selected {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		var version *int64
		if raw := selected[id][currentCol]; raw != nil {
			v, ok := raw.(int64)
			if !ok {
				return nil, nil, errors.New("invalid current version")
			}
			version = &v
		}
		step := knowledgeGitStep{id: id, version: version}
		output, err := build(id, version)
		if err != nil {
			return nil, nil, err
		}
		files[step] = output
		steps = append(steps, step)
	}
	return files, steps, nil
}

func verifyKnowledgeImport(checkout, directory string, expected, actual knowledgeGitMarker, files map[knowledgeGitStep]map[string][]byte, steps []knowledgeGitStep) error {
	state := map[string][]byte{}
	for i := 0; i < actual.Step && i < len(steps); i++ {
		for name, data := range files[steps[i]] {
			if data == nil {
				delete(state, name)
			} else {
				state[name] = data
			}
		}
	}
	if actual.Step > 0 {
		state[".gitattributes"] = []byte(knowledgeGitAttributes)
	}
	expected.Step, expected.Complete = actual.Step, actual.Complete
	marker, err := knowledgeJSON(expected)
	if err != nil {
		return err
	}
	state["manifest.json"] = marker
	err = filepath.WalkDir(filepath.Join(checkout, directory), func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return errors.New("knowledge import contains a symlink")
		}
		if entry.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(filepath.Join(checkout, directory), path)
		if err != nil {
			return err
		}
		want, ok := state[rel]
		if !ok {
			return fmt.Errorf("unexpected file in knowledge import: %s", rel)
		}
		got, err := storage.ReadKnowledgeImportFile(checkout, filepath.Join(directory, rel))
		if err != nil {
			return err
		}
		if !bytes.Equal(got, want) {
			return fmt.Errorf("knowledge import file differs: %s", rel)
		}
		delete(state, rel)
		return nil
	})
	if err != nil {
		return err
	}
	if len(state) != 0 {
		return errors.New("knowledge import is missing recorded files")
	}
	return nil
}
