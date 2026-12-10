package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	client "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
)

func TestToolsReviewsRealGateway(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AMUX_REVIEWS_KEY", "fixture-key")
	t.Setenv("AMUX_GATEWAY_PROJECT", "demo")
	t.Setenv("AMUX_AGENT_SESSION_ID", "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa")
	t.Setenv("AMUX_AGENT_INSTANCE_ID", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb")
	t.Setenv("AMUX_AGENT_PROVIDER", "codex")
	t.Setenv("AMUX_AGENT_OS", "linux")
	store, err := storage.Open(t.Context(), filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err = store.InsertProject(t.Context(), storage.Project{Ident: "demo", ChannelName: "demo", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	handler, err := gateway.NewHandler(store, "fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
	var calls atomic.Int32
	var malformed atomic.Bool
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if malformed.Load() {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{},"provenance":{}}`))
			return
		}
		handler.ServeHTTP(w, r)
	}))
	defer host.Close()
	if err = config.SaveClient(filepath.Join(home, ".amux", "config.yaml"), config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_REVIEWS_KEY"}); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err = os.WriteFile(filepath.Join(root, "body.md"), []byte("# Design"), 0600); err != nil {
		t.Fatal(err)
	}
	bodyPath := "body.md"
	if runtime.GOOS != "windows" {
		if err := os.Mkdir(filepath.Join(root, "child"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(root, "child"), filepath.Join(root, "link")); err != nil {
			t.Fatal(err)
		}
		bodyPath = "link/../body.md"
	}
	run := func(args ...string) (string, error) {
		out, _, e := runTextCommand(t, append([]string{"tools", "--directory", root, "reviews"}, args...), "")
		return out, e
	}
	decode := func(out string, v any) {
		t.Helper()
		_, raw, ok := strings.Cut(out, "data:\n")
		if !ok {
			t.Fatalf("missing data: %s", out)
		}
		if e := json.Unmarshal([]byte(raw), v); e != nil {
			t.Fatal(e)
		}
	}
	out, err := run("create", "--title", "Review", "--body-file", bodyPath, "--actor-display-name", "Reviewer", "--idempotency-key", "create")
	if err != nil {
		t.Fatalf("create %s: %v", out, err)
	}
	var created client.ReviewCreated
	decode(out, &created)
	if created.Version == nil || !strings.Contains(out, `"display_name":"Reviewer"`) {
		t.Fatalf("create %s", out)
	}
	firstCreate, err := run("create", "--title", "No body", "--idempotency-key", "no-dedup")
	if err != nil {
		t.Fatal(err)
	}
	secondCreate, err := run("create", "--title", "No body", "--idempotency-key", "no-dedup")
	if err != nil {
		t.Fatal(err)
	}
	var firstEmpty, secondEmpty client.ReviewCreated
	decode(firstCreate, &firstEmpty)
	decode(secondCreate, &secondEmpty)
	if firstEmpty.Version != nil || secondEmpty.Version != nil || firstEmpty.Artifact.ArtifactID == secondEmpty.Artifact.ArtifactID {
		t.Fatalf("create unexpectedly reused or created version: %+v %+v", firstEmpty, secondEmpty)
	}
	id, version := created.Artifact.ArtifactID, created.Version.ArtifactVersionID
	out, err = run("start-round", "--source-artifact-version-id", version, "--round-id", "round-a", "--read-set", `{"large":9007199254740993}`, id)
	if err != nil {
		t.Fatalf("round %s: %v", out, err)
	}
	var round client.ReviewRound
	decode(out, &round)
	runID := round.WorkflowRun.WorkflowRunID
	out, err = run("contribute", "--phase", "pass_1", "--body", "Review text", "--idempotency-key", "pass", id, runID)
	if err != nil {
		t.Fatalf("contribute %s: %v", out, err)
	}
	var contribution storage.ArtifactContribution
	decode(out, &contribution)
	for _, input := range []string{`["alpha",9007199254740993]`, `9007199254740993`, `null`} {
		out, err = run("contribute", "--phase", "pass_1", "--body", "value", "--read-set", input, id, runID)
		if err != nil {
			t.Fatalf("read-set %s: %s: %v", input, out, err)
		}
		var record storage.ArtifactContribution
		decode(out, &record)
		var compact bytes.Buffer
		if err := json.Compact(&compact, record.ReadSet); err != nil {
			t.Fatal(err)
		}
		if input != "null" && compact.String() != input {
			t.Fatalf("read-set %s changed to %s", input, record.ReadSet)
		}
		if input == "null" && !strings.Contains(string(record.ReadSet), version) {
			t.Fatalf("null read-set did not use gateway default: %s", record.ReadSet)
		}
	}
	readset := fmt.Sprintf(`{"contributions":[%q],"large":9007199254740993}`, contribution.ContributionID)
	if err = os.WriteFile(filepath.Join(root, "set.json"), []byte(readset), 0600); err != nil {
		t.Fatal(err)
	}
	out, err = run("contributions", "--round-id", "round-a", id)
	if err != nil || !strings.Contains(out, contribution.ContributionID) {
		t.Fatalf("list %s: %v", out, err)
	}
	out, err = run("synthesize", "--body", "Synthesis", "--read-set-file", "set.json", "--no-create-version", id, runID)
	if err != nil {
		t.Fatalf("synthesis %s: %v", out, err)
	}
	var synthesis client.ReviewSynthesis
	decode(out, &synthesis)
	if synthesis.Version != nil || !strings.Contains(out, "9007199254740993") {
		t.Fatalf("synthesis %s", out)
	}
	out, err = run("state", "--review-state", "accepted", "--idempotency-key", "state", id)
	if err != nil {
		t.Fatalf("state %s: %v", out, err)
	}
	out, err = run("state", "--review-state", "rejected", "--idempotency-key", "state", id)
	if err != nil {
		t.Fatalf("state key reuse %s: %v", out, err)
	}
	current, err := store.Artifact(t.Context(), "demo", id)
	if err != nil || current.ReviewState != "rejected" {
		t.Fatalf("state key reuse: %+v %v", current, err)
	}
	before := calls.Load()
	for _, args := range [][]string{{"create", "--title", "x", "--body", ""}, {"create", "--title", "x", "--body", "x", "--body-file", "body.md"}, {"start-round", "--source-artifact-version-id", version, "--read-set", "[", id}, {"synthesize", "--body", "x", id, runID}, {"synthesize", "--body", "x", "--read-set", "{}", "--read-set-file", "set.json", id, runID}, {"state", "--project", "other", "--review-state", "approved", id}, {"state", "--agent-id", "cccccccc-cccc-4ccc-8ccc-cccccccccccc", "--review-state", "approved", id}} {
		if _, e := run(args...); e == nil {
			t.Fatalf("accepted invalid args %v", args)
		}
	}
	if calls.Load() != before {
		t.Fatal("invalid request reached gateway")
	}
	malformed.Store(true)
	before = calls.Load()
	if _, err = run("create", "--title", "uncertain"); err == nil || !strings.Contains(err.Error(), "uncertain") || calls.Load() != before+1 {
		t.Fatalf("malformed receipt: %v, calls=%d", err, calls.Load()-before)
	}
}
