package client

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/nitecon/amux/storage"
)

const skillBytesLimit = 2 << 20

// skillRequest uses the client's authenticated transport for the gateway's
// binary skill endpoint and never includes server bodies in errors.
func (c *Client) skillRequest(ctx context.Context, method, path, kind string, body []byte) ([]byte, http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(body))
	if err != nil {
		return nil, nil, fmt.Errorf("invalid gateway request")
	}
	req.Header = c.headers(nil) // nil selects the client caller, when bound
	if method == http.MethodPut {
		req.Header.Set("X-Kind", kind)
		if kind == "skill" {
			req.Header.Set("Content-Type", "application/zip")
		} else {
			req.Header.Set("Content-Type", "text/markdown")
		}
	}
	response, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		if e := manifestError(err); e != nil {
			return nil, nil, e
		}
		return nil, nil, ErrUnavailable
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, nil, &HTTPError{Status: response.StatusCode}
	}
	if method == http.MethodDelete && response.StatusCode != http.StatusNoContent {
		return nil, nil, fmt.Errorf("invalid skill deletion response")
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, skillBytesLimit+1))
	if err != nil {
		return nil, nil, ErrUnavailable
	}
	if len(raw) > skillBytesLimit {
		return nil, nil, ErrResponseTooLarge
	}
	return raw, response.Header, nil
}
func skillPath(name string) (string, error) {
	if strings.TrimSpace(name) == "" {
		return "", fmt.Errorf("skill name is required")
	}
	return "/v1/skills/" + url.PathEscape(name), nil
}

func (c *Client) ListSkills(ctx context.Context) ([]storage.SkillMeta, error) {
	raw, _, err := c.skillRequest(ctx, http.MethodGet, "/v1/skills", "", nil)
	if err != nil {
		return nil, err
	}
	var items []storage.SkillMeta
	if json.Unmarshal(raw, &items) != nil || items == nil {
		return nil, fmt.Errorf("invalid skill list response")
	}
	return items, nil
}
func (c *Client) DownloadSkill(ctx context.Context, name string) (string, []byte, error) {
	path, err := skillPath(name)
	if err != nil {
		return "", nil, err
	}
	raw, header, err := c.skillRequest(ctx, http.MethodGet, path, "", nil)
	if err != nil {
		return "", nil, err
	}
	kind := header.Get("X-Kind")
	if _, present := header[http.CanonicalHeaderKey("X-Kind")]; !present {
		kind = "skill"
		if strings.HasPrefix(header.Get("Content-Type"), "text/markdown") {
			kind = "command"
		}
	}
	return kind, raw, nil
}
func (c *Client) UploadSkill(ctx context.Context, name, kind string, body []byte) error {
	path, err := skillPath(name)
	if err != nil {
		return err
	}
	if kind != "skill" && kind != "command" && kind != "agent" {
		return fmt.Errorf("invalid skill kind")
	}
	if len(body) > skillBytesLimit {
		return fmt.Errorf("skill exceeds upload limit")
	}
	raw, _, err := c.skillRequest(ctx, http.MethodPut, path, kind, body)
	if err != nil {
		return fmt.Errorf("skill upload outcome uncertain; inspect gateway before retrying: %w", err)
	}
	var receipt struct {
		Name, Kind, Checksum string
		Size                 int64
	}
	sum := sha256.Sum256(body)
	if json.Unmarshal(raw, &receipt) != nil || receipt.Name != name || receipt.Kind != kind || receipt.Size != int64(len(body)) || receipt.Checksum != hex.EncodeToString(sum[:]) {
		return fmt.Errorf("skill upload outcome uncertain; inspect gateway before retrying")
	}
	return nil
}
func (c *Client) DeleteSkill(ctx context.Context, name string) error {
	path, err := skillPath(name)
	if err != nil {
		return err
	}
	_, _, err = c.skillRequest(ctx, http.MethodDelete, path, "", nil)
	if err != nil {
		return fmt.Errorf("skill deletion outcome uncertain; inspect gateway before retrying: %w", err)
	}
	return nil
}
