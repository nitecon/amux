package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/identity/agent"
)

func TestNativeArtifactMCPRealGateway(t *testing.T) {
	for _, enforced := range []bool{false, true} {
		t.Run(fmt.Sprint(enforced), func(t *testing.T) {
			ctx := t.Context()
			t.Setenv("HOME", t.TempDir())
			t.Setenv("USERPROFILE", t.TempDir())
			t.Setenv("AMUX_BUNDLED_DIR", t.TempDir())
			t.Setenv("AMUX_ARTIFACT_FIXTURE_KEY", "fixture-key")
			store, err := openMCPFixture(ctx, filepath.Join(t.TempDir(), "artifact.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = store.Close() })
			for _, name := range []string{"alpha", "private"} {
				if err := store.InsertProject(ctx, storage.Project{Ident: name, ChannelName: name, Kind: "adhoc"}); err != nil {
					t.Fatal(err)
				}
			}
			creator, err := store.ResolveArtifactActor(ctx, storage.ArtifactActorIdentity{ActorType: "user", DisplayName: "Fixture"})
			if err != nil {
				t.Fatal(err)
			}
			create := func(project, title string) *storage.Artifact {
				a, e := store.CreateArtifact(ctx, storage.ArtifactInsert{ProjectIdent: project, Kind: "spec", Title: title, CreatedByActorID: creator.ActorID})
				if e != nil {
					t.Fatal(e)
				}
				return a
			}
			a := create("alpha", "Fixture spec")
			private := create("private", "Private spec")
			firstBody, secondBody := "first line\n", "second line\n"
			first, err := store.CreateArtifactVersion(ctx, "alpha", a.ArtifactID, storage.ArtifactVersionInsert{Body: &firstBody, CreatedByActorID: creator.ActorID})
			if err != nil {
				t.Fatal(err)
			}
			second, err := store.CreateArtifactVersion(ctx, "alpha", a.ArtifactID, storage.ArtifactVersionInsert{ParentVersionID: &first.Record.ArtifactVersionID, Body: &secondBody, CreatedByActorID: creator.ActorID})
			if err != nil {
				t.Fatal(err)
			}
			handler, err := gateway.New(store, "fixture-key", gateway.HandlerConfig{ArtifactAuthEnforced: enforced})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = handler.ShutdownStreams(context.Background()) })
			server := httptest.NewServer(handler)
			t.Cleanup(server.Close)
			configPath, err := config.DefaultClientPath()
			if err != nil {
				t.Fatal(err)
			}
			if err := config.SaveClient(configPath, config.Client{GatewayEndpoint: server.URL, APIKeyEnv: "AMUX_ARTIFACT_FIXTURE_KEY"}); err != nil {
				t.Fatal(err)
			}
			actor := agent.Origin{SessionID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", InstanceID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", Provider: "antigravity", OS: "linux"}
			directory := t.TempDir()
			runCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			serverTransport, clientTransport := sdk.NewInMemoryTransports()
			done := make(chan error, 1)
			go func() {
				done <- Start(runCtx, serverTransport, Binding{Native: true, Project: "alpha", ConversationID: "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee", Origin: actor, Directory: &directory})
			}()
			t.Cleanup(func() {
				cancel()
				if err := <-done; err != nil {
					t.Error(err)
				}
			})
			sdkClient := sdk.NewClient(&sdk.Implementation{Name: "artifact-fixture", Version: "1"}, nil)
			session, err := sdkClient.Connect(runCtx, clientTransport, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = session.Close() })
			call := func(name string, args any, out any) {
				t.Helper()
				res, e := session.CallTool(runCtx, &sdk.CallToolParams{Name: name, Arguments: args})
				if e != nil || res.IsError || len(res.Content) != 1 {
					t.Fatalf("%s: %+v %v", name, res, e)
				}
				block, ok := res.Content[0].(*sdk.TextContent)
				if !ok {
					t.Fatalf("content %T", res.Content[0])
				}
				if e = json.Unmarshal([]byte(block.Text), out); e != nil {
					t.Fatalf("%s decode: %v %s", name, e, block.Text)
				}
			}
			var list gatewayclient.ArtifactRead[[]storage.Artifact]
			call("artifact_list", map[string]any{"query": "Fixture"}, &list)
			if len(list.Data) != 1 || list.Data[0].ArtifactID != a.ArtifactID {
				t.Fatalf("list %+v", list)
			}
			var detail gatewayclient.ArtifactRead[gatewayclient.ArtifactDetail]
			call("artifact_get", map[string]any{"id": a.ArtifactID}, &detail)
			if detail.Data.Artifact.ArtifactID != a.ArtifactID {
				t.Fatalf("detail %+v", detail)
			}
			var versions gatewayclient.ArtifactRead[[]gatewayclient.ArtifactVersion]
			call("artifact_versions", map[string]any{"id": a.ArtifactID}, &versions)
			if len(versions.Data) != 2 {
				t.Fatalf("versions %+v", versions)
			}
			var diff gatewayclient.ArtifactRead[gatewayclient.ArtifactDiff]
			call("artifact_diff", map[string]any{"id": a.ArtifactID, "from_version_id": first.Record.ArtifactVersionID, "to_version_id": second.Record.ArtifactVersionID}, &diff)
			if !strings.Contains(diff.Data.Diff, "-first line") || !strings.Contains(diff.Data.Diff, "+second line") {
				t.Fatalf("diff %+v", diff)
			}
			var added gatewayclient.ArtifactCommentMutation
			args := map[string]any{"id": a.ArtifactID, "body": "fixture comment", "idempotency_key": "fixture-add"}
			call("artifact_comment_add", args, &added)
			if added.Data.TargetKind != "artifact" || added.Data.TargetID != a.ArtifactID || added.Provenance.Actor.AgentID == nil || *added.Provenance.Actor.AgentID != actor.SessionID || added.Provenance.Actor.AgentSystem == nil || *added.Provenance.Actor.AgentSystem != "other" || *added.Provenance.Replay {
				t.Fatalf("add %+v", added)
			}
			var replay gatewayclient.ArtifactCommentMutation
			args["body"] = "changed body with same key"
			call("artifact_comment_add", args, &replay)
			if !*replay.Provenance.Replay || replay.Data.CommentID != added.Data.CommentID || replay.Data.Body != "fixture comment" {
				t.Fatalf("replay %+v", replay)
			}
			var resolved gatewayclient.ArtifactCommentMutation
			call("artifact_comment_resolve", map[string]any{"id": a.ArtifactID, "comment_id": added.Data.CommentID, "note": "done", "idempotency_key": "resolve-key"}, &resolved)
			if resolved.Data.State != "resolved" {
				t.Fatalf("resolve %+v", resolved)
			}
			var reopened gatewayclient.ArtifactCommentMutation
			call("artifact_comment_reopen", map[string]any{"id": a.ArtifactID, "comment_id": added.Data.CommentID, "idempotency_key": "reopen-key"}, &reopened)
			if reopened.Data.State != "open" {
				t.Fatalf("reopen %+v", reopened)
			}
			var comments gatewayclient.ArtifactRead[[]storage.ArtifactComment]
			call("artifact_comments", map[string]any{"id": a.ArtifactID}, &comments)
			if len(comments.Data) != 2 || comments.Data[1].Body != "reopened comment" {
				t.Fatalf("comments %+v", comments)
			}
			foreign, e := session.CallTool(runCtx, &sdk.CallToolParams{Name: "artifact_get", Arguments: map[string]any{"id": private.ArtifactID}})
			if e == nil && !foreign.IsError {
				t.Fatal("foreign artifact accessible")
			}
			spoof, e := session.CallTool(runCtx, &sdk.CallToolParams{Name: "artifact_comment_add", Arguments: map[string]any{"id": a.ArtifactID, "body": "spoof", "project": "private"}})
			if e == nil && !spoof.IsError {
				t.Fatal("project override accepted")
			}
		})
	}
}
