package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/identity/agent"
)

func TestDesignReviewMCPRealGateway(t *testing.T) {
	for _, enforced := range []bool{false, true} {
		t.Run(fmt.Sprint(enforced), func(t *testing.T) {
			ctx := t.Context()
			t.Setenv("HOME", t.TempDir())
			t.Setenv("USERPROFILE", t.TempDir())
			t.Setenv("AMUX_BUNDLED_DIR", t.TempDir())
			t.Setenv("AMUX_REVIEW_FIXTURE_KEY", "fixture-key")
			store, err := openMCPFixture(ctx, filepath.Join(t.TempDir(), "review.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = store.Close() })
			for _, p := range []string{"alpha", "private"} {
				if err := store.InsertProject(ctx, storage.Project{Ident: p, ChannelName: p, Kind: "adhoc"}); err != nil {
					t.Fatal(err)
				}
			}
			handler, err := gateway.New(store, "fixture-key", gateway.HandlerConfig{ArtifactAuthEnforced: enforced})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = handler.ShutdownStreams(context.Background()) })
			host := httptest.NewServer(handler)
			t.Cleanup(host.Close)
			path, err := config.DefaultClientPath()
			if err != nil {
				t.Fatal(err)
			}
			if err := config.SaveClient(path, config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_REVIEW_FIXTURE_KEY"}); err != nil {
				t.Fatal(err)
			}
			actor := agent.Origin{SessionID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", InstanceID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", Provider: "codex", OS: "linux"}
			dir := t.TempDir()
			runCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			sv, cl := sdk.NewInMemoryTransports()
			done := make(chan error, 1)
			go func() {
				done <- Start(runCtx, sv, Binding{Native: true, Project: "alpha", ConversationID: "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee", Origin: actor, Directory: &dir})
			}()
			t.Cleanup(func() {
				cancel()
				if err := <-done; err != nil {
					t.Error(err)
				}
			})
			sdkClient := sdk.NewClient(&sdk.Implementation{Name: "review-fixture", Version: "1"}, nil)
			session, err := sdkClient.Connect(runCtx, cl, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = session.Close() })
			call := func(name string, args any, out any) {
				t.Helper()
				r, e := session.CallTool(runCtx, &sdk.CallToolParams{Name: name, Arguments: args})
				if e != nil || r.IsError || len(r.Content) != 1 {
					t.Fatalf("%s: %+v %v", name, r, e)
				}
				text, ok := r.Content[0].(*sdk.TextContent)
				if !ok {
					t.Fatalf("content %T", r.Content[0])
				}
				if e = json.Unmarshal([]byte(text.Text), out); e != nil {
					t.Fatalf("%s decode %v: %s", name, e, text.Text)
				}
			}
			var created gatewayclient.ArtifactMutation[gatewayclient.ReviewCreated]
			createArgs := map[string]any{"title": "Fixture review", "body": "Source design", "idempotency_key": "create-once"}
			call("design_review_create", createArgs, &created)
			if created.Data.Version == nil || created.Data.Artifact.ProjectIdent != "alpha" {
				t.Fatalf("create %+v", created)
			}
			var duplicate gatewayclient.ArtifactMutation[gatewayclient.ReviewCreated]
			call("design_review_create", createArgs, &duplicate)
			if duplicate.Data.Artifact.ArtifactID == created.Data.Artifact.ArtifactID || *duplicate.Provenance.Replay {
				t.Fatalf("create was incorrectly presented as deduplicated %+v", duplicate)
			}
			id := created.Data.Artifact.ArtifactID
			version := created.Data.Version.ArtifactVersionID
			var round gatewayclient.ArtifactMutation[gatewayclient.ReviewRound]
			roundArgs := map[string]any{"id": id, "source_artifact_version_id": version, "idempotency_key": "round-key"}
			call("design_review_start_round", roundArgs, &round)
			if round.Data.WorkflowRun == nil {
				t.Fatal("missing run")
			}
			run := round.Data.WorkflowRun.WorkflowRunID
			var roundReplay gatewayclient.ArtifactMutation[gatewayclient.ReviewRound]
			call("design_review_start_round", roundArgs, &roundReplay)
			if !*roundReplay.Provenance.Replay || roundReplay.Data.WorkflowRun.WorkflowRunID != run {
				t.Fatalf("round replay %+v", roundReplay)
			}
			var pass gatewayclient.ArtifactMutation[storage.ArtifactContribution]
			call("design_review_contribute", map[string]any{"id": id, "run_id": run, "phase": "pass_1", "body": "First pass", "idempotency_key": "pass-one"}, &pass)
			if pass.Data.TargetID != version {
				t.Fatalf("pass %+v", pass)
			}
			var synth gatewayclient.ArtifactMutation[gatewayclient.ReviewSynthesis]
			synthArgs := map[string]any{"id": id, "run_id": run, "read_set": map[string]any{"contributions": []string{pass.Data.ContributionID}}, "body": "Synthesis", "create_version": false, "idempotency_key": "synth-key"}
			call("design_review_synthesize", synthArgs, &synth)
			if synth.Data.Version != nil || synth.Data.Artifact.ReviewState != "needs_user_decision" {
				t.Fatalf("synthesis %+v", synth)
			}
			var synthReplay gatewayclient.ArtifactMutation[gatewayclient.ReviewSynthesis]
			call("design_review_synthesize", synthArgs, &synthReplay)
			if *synthReplay.Provenance.Replay || synthReplay.Data.Contribution.ContributionID != synth.Data.Contribution.ContributionID {
				t.Fatalf("no-version replay behavior %+v", synthReplay)
			}
			var passTwo gatewayclient.ArtifactMutation[storage.ArtifactContribution]
			call("design_review_contribute", map[string]any{"id": id, "run_id": run, "phase": "pass_2", "body": "Second pass", "read_set": map[string]any{"contributions": []string{pass.Data.ContributionID}}, "idempotency_key": "pass-two"}, &passTwo)
			var withVersion gatewayclient.ArtifactMutation[gatewayclient.ReviewSynthesis]
			call("design_review_synthesize", map[string]any{"id": id, "run_id": run, "read_set": map[string]any{"contributions": []string{passTwo.Data.ContributionID}}, "body": "Final synthesis", "idempotency_key": "synth-version"}, &withVersion)
			if withVersion.Data.Version == nil || withVersion.Data.Version.ArtifactID != id {
				t.Fatalf("default synthesis version %+v", withVersion)
			}
			var state gatewayclient.ArtifactMutation[gatewayclient.ReviewState]
			stateArgs := map[string]any{"id": id, "review_state": "accepted", "idempotency_key": "state-key"}
			call("design_review_state", stateArgs, &state)
			if state.Data.Artifact.ReviewState != "accepted" {
				t.Fatalf("state %+v", state)
			}
			stateArgs["review_state"] = "rejected"
			var stateReplay gatewayclient.ArtifactMutation[gatewayclient.ReviewState]
			call("design_review_state", stateArgs, &stateReplay)
			if !*stateReplay.Provenance.Replay || stateReplay.Data.Artifact.ReviewState != "rejected" || stateReplay.Data.Contribution.ContributionID != state.Data.Contribution.ContributionID {
				t.Fatalf("state replay behavior %+v", stateReplay)
			}
			var contributions gatewayclient.ArtifactRead[[]storage.ArtifactContribution]
			call("design_review_contributions", map[string]any{"id": id, "phase": "pass_1"}, &contributions)
			if len(contributions.Data) != 1 || contributions.Data[0].ContributionID != pass.Data.ContributionID {
				t.Fatalf("contributions %+v", contributions)
			}
			spoof, e := session.CallTool(runCtx, &sdk.CallToolParams{Name: "design_review_create", Arguments: map[string]any{"title": "bad", "project": "private"}})
			if e == nil && !spoof.IsError {
				t.Fatal("project override accepted")
			}
			creator, err := store.ResolveArtifactActor(ctx, storage.ArtifactActorIdentity{ActorType: "user", DisplayName: "other"})
			if err != nil {
				t.Fatal(err)
			}
			foreign, err := store.CreateArtifact(ctx, storage.ArtifactInsert{ProjectIdent: "private", Kind: "design_review", Title: "Private", CreatedByActorID: creator.ActorID})
			if err != nil {
				t.Fatal(err)
			}
			bad, e := session.CallTool(runCtx, &sdk.CallToolParams{Name: "design_review_state", Arguments: map[string]any{"id": foreign.ArtifactID, "review_state": "accepted"}})
			if e == nil && !bad.IsError {
				t.Fatal("foreign review modified")
			}
		})
	}
}
