package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// SpecSource contains the local manifest and referenced file contents to send
// to the bound project's existing gateway API.
type SpecSource struct {
	Title      string
	Manifest   json.RawMessage
	FileBodies map[string]string
	SourceDoc  *string
	Body       string
}

type SpecSourceOptions struct {
	Title, SourceDoc, Body, BodyFile *string
}

// PrepareSpecSource loads a manifest and applies explicit local overrides.
func PrepareSpecSource(ctx context.Context, directory, input string, options SpecSourceOptions) (*SpecSource, error) {
	if options.Body != nil && options.BodyFile != nil {
		return nil, fmt.Errorf("body and body_file are mutually exclusive")
	}
	source, err := LoadSpecSource(ctx, directory, input)
	if err != nil {
		return nil, err
	}
	if options.Title != nil {
		if err := ValidateSpecTitle(*options.Title); err != nil {
			return nil, err
		}
		source.Title = *options.Title
	}
	if options.SourceDoc != nil {
		if strings.TrimSpace(*options.SourceDoc) == "" {
			return nil, fmt.Errorf("source_doc must not be empty")
		}
		source.SourceDoc = options.SourceDoc
	}
	if options.Body != nil {
		source.Body = *options.Body
	}
	if options.BodyFile != nil {
		source.Body, err = readUTF8File(ctx, directory, *options.BodyFile)
		if err != nil {
			return nil, err
		}
	}
	return source, nil
}

// ValidateSpecTitle checks the required title of a new spec import.
func ValidateSpecTitle(title string) error {
	if strings.TrimSpace(title) == "" {
		return fmt.Errorf("title must not be empty")
	}
	return nil
}

// LoadSpecSource loads a checkout-relative manifest and its existing files.
// Directory precedence and file-body selection follow agent-tools v2.0.0,
// distributed under the Apache License, Version 2.0.
func LoadSpecSource(ctx context.Context, directory, input string) (*SpecSource, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	manifest, err := checkoutPath(directory, input)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(manifest)
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		found := false
		for _, name := range []string{"manifest.yaml", "manifest.yml", "manifest.json"} {
			p, e := checkoutPath(manifest, name)
			if e != nil {
				return nil, e
			}
			if _, e = os.Stat(p); e == nil {
				manifest = p
				found = true
				break
			} else if !os.IsNotExist(e) {
				return nil, e
			}
		}
		if !found {
			return nil, fmt.Errorf("no manifest.yaml, manifest.yml, or manifest.json found in %s", input)
		}
	}
	data, err := os.ReadFile(manifest)
	if err != nil {
		return nil, err
	}
	if !utf8.Valid(data) {
		return nil, fmt.Errorf("manifest is not UTF-8")
	}
	var parsed any
	switch ext := strings.ToLower(filepath.Ext(manifest)); ext {
	case ".json":
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.UseNumber()
		err = decoder.Decode(&parsed)
		if err == nil {
			var extra any
			if e := decoder.Decode(&extra); e != io.EOF {
				err = fmt.Errorf("expected one JSON value")
			}
		}
	case ".yaml", ".yml", "":
		err = yaml.Unmarshal(data, &parsed)
	default:
		return nil, fmt.Errorf("unsupported manifest extension %s; use JSON, YAML, or YML", ext)
	}
	if err != nil {
		return nil, fmt.Errorf("parse manifest: %w", err)
	}
	raw, err := json.Marshal(parsed)
	if err != nil {
		return nil, err
	}
	obj, _ := parsed.(map[string]any)
	title := ""
	hasTitle := false
	if meta, ok := obj["metadata"].(map[string]any); ok {
		title, hasTitle = meta["title"].(string)
	}
	if !hasTitle {
		title, hasTitle = obj["title"].(string)
	}
	if !hasTitle {
		title = strings.TrimSuffix(filepath.Base(manifest), filepath.Ext(manifest))
	}
	var source *string
	if s, ok := obj["source_doc"].(string); ok {
		source = &s
	}
	bodies := map[string]string{}
	collect := func(item any) error {
		fields, _ := item.(map[string]any)
		v, ok := fields["spec_file"]
		if !ok {
			v = fields["file_path"]
		}
		name, _ := v.(string)
		name = strings.TrimSpace(name)
		if name == "" {
			return nil
		}
		if _, ok := bodies[name]; ok {
			return nil
		}
		path, e := checkoutPath(parentPath(manifest), name)
		if e != nil {
			return e
		}
		b, e := os.ReadFile(path)
		if os.IsNotExist(e) {
			return nil
		}
		if e != nil {
			return e
		}
		if !utf8.Valid(b) {
			return fmt.Errorf("spec file is not UTF-8")
		}
		bodies[name] = string(b)
		return nil
	}
	if items, ok := obj["items"].([]any); ok {
		for _, v := range items {
			if err = collect(v); err != nil {
				return nil, err
			}
		}
	}
	if phases, ok := obj["phases"].([]any); ok {
		for _, v := range phases {
			phase, _ := v.(map[string]any)
			if tasks, ok := phase["tasks"].([]any); ok {
				for _, task := range tasks {
					if err = collect(task); err != nil {
						return nil, err
					}
				}
			}
		}
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	return &SpecSource{Title: title, Manifest: raw, FileBodies: bodies, SourceDoc: source, Body: fmt.Sprintf("Imported spec manifest from %s with %d embedded spec file(s).", manifest, len(bodies))}, nil
}
