package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	client "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/worker/identity/agent"
)

func TestSpecMCPLifecycleRealGateway(t *testing.T) {
	for _, enforced := range []bool{false, true} {
		t.Run(fmt.Sprint(enforced), func(t *testing.T) {
			ctx := t.Context()
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			t.Setenv("AMUX_BUNDLED_DIR", t.TempDir())
			t.Setenv("AMUX_SPEC_TEST_KEY", "fixture-key")
			store, err := openMCPFixture(ctx, filepath.Join(t.TempDir(), "db.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = store.Close() })
			if err = store.InsertProject(ctx, storage.Project{Ident: "demo", ChannelName: "demo", Kind: "adhoc"}); err != nil {
				t.Fatal(err)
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
			if err = config.SaveClient(path, config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_SPEC_TEST_KEY"}); err != nil {
				t.Fatal(err)
			}
			root := t.TempDir()
			manifest := `{"metadata":{"title":"Feature"},"items":[{"manifest_item_id":"item-1","title":"One","spec_file":"one.md"}]}`
			if err = os.WriteFile(filepath.Join(root, "manifest.json"), []byte(manifest), 0600); err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(filepath.Join(root, "one.md"), []byte("checkout one"), 0600); err != nil {
				t.Fatal(err)
			}
			actor := agent.Origin{SessionID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", InstanceID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", Provider: "codex", OS: "linux"}
			srv, cli := sdk.NewInMemoryTransports()
			runCtx, cancel := context.WithCancel(ctx)
			done := make(chan error, 1)
			go func() {
				done <- Start(runCtx, srv, Binding{Native: true, Project: "demo", ConversationID: "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee", Origin: actor, Directory: &root})
			}()
			t.Cleanup(func() {
				cancel()
				if err := <-done; err != nil {
					t.Error(err)
				}
			})
			session, err := sdk.NewClient(&sdk.Implementation{Name: "spec-fixture", Version: "1"}, nil).Connect(runCtx, cli, nil)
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
				text := res.Content[0].(*sdk.TextContent).Text
				if e = json.Unmarshal([]byte(text), out); e != nil {
					t.Fatalf("%s: %s: %v", name, text, e)
				}
			}
			var imported client.ArtifactMutation[client.SpecImportData]
			call("spec_import", map[string]any{"file": "manifest.json"}, &imported)
			id := imported.Data.Artifact.ArtifactID
			first := imported.Data.Version.ArtifactVersionID
			var version client.ArtifactMutation[storage.ArtifactVersion]
			call("spec_version", map[string]any{"id": id, "file": "manifest.json", "parent_version_id": first}, &version)
			var accepted client.ArtifactMutation[storage.ArtifactContribution]
			call("spec_accept", map[string]any{"id": id, "version_id": version.Data.ArtifactVersionID}, &accepted)
			var fetched client.ArtifactRead[client.SpecManifest]
			call("spec_manifest", map[string]any{"id": id}, &fetched)
			if len(fetched.Data.Items) != 1 || fetched.Data.Items[0].SpecBody == nil || *fetched.Data.Items[0].SpecBody != "checkout one" {
				t.Fatalf("manifest: %+v", fetched.Data)
			}
			var item client.ArtifactRead[client.SpecManifestItem]
			call("spec_manifest_item", map[string]any{"id": id, "item_id": "item-1", "version_id": version.Data.ArtifactVersionID}, &item)
			if item.Data.ManifestItemID != "item-1" {
				t.Fatal(item)
			}
			bad, e := session.CallTool(runCtx, &sdk.CallToolParams{Name: "spec_import", Arguments: map[string]any{"file": "manifest.json", "body": "x", "body_file": "one.md"}})
			if e != nil || !bad.IsError {
				t.Fatalf("body conflict: %+v %v", bad, e)
			}
			bad, e = session.CallTool(runCtx, &sdk.CallToolParams{Name: "spec_accept", Arguments: map[string]any{"id": id, "version_id": version.Data.ArtifactVersionID, "file": "manifest.json"}})
			if e != nil || !bad.IsError {
				t.Fatalf("unexpected argument: %+v %v", bad, e)
			}
			otherRoot := t.TempDir()
			if err := os.WriteFile(filepath.Join(otherRoot, "manifest.json"), []byte(manifest), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(otherRoot, "one.md"), []byte("checkout two"), 0600); err != nil {
				t.Fatal(err)
			}
			otherServer, otherClient := sdk.NewInMemoryTransports()
			otherDone := make(chan error, 1)
			otherCtx, otherCancel := context.WithCancel(runCtx)
			go func() {
				otherDone <- Start(otherCtx, otherServer, Binding{Native: true, Project: "demo", ConversationID: "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee", Origin: actor, Directory: &otherRoot})
			}()
			t.Cleanup(func() {
				otherCancel()
				if err := <-otherDone; err != nil {
					t.Error(err)
				}
			})
			otherSession, err := sdk.NewClient(&sdk.Implementation{Name: "other-spec-fixture", Version: "1"}, nil).Connect(otherCtx, otherClient, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = otherSession.Close() })
			result, err := otherSession.CallTool(runCtx, &sdk.CallToolParams{Name: "spec_import", Arguments: map[string]any{"file": "manifest.json"}})
			if err != nil || result.IsError || len(result.Content) != 1 {
				t.Fatalf("second checkout: %+v %v", result, err)
			}
			var other client.ArtifactMutation[client.SpecImportData]
			if err = json.Unmarshal([]byte(result.Content[0].(*sdk.TextContent).Text), &other); err != nil {
				t.Fatal(err)
			}
			var otherManifest client.ArtifactRead[client.SpecManifest]
			call("spec_manifest", map[string]any{"id": other.Data.Artifact.ArtifactID}, &otherManifest)
			if len(otherManifest.Data.Items) != 1 || otherManifest.Data.Items[0].SpecBody == nil || *otherManifest.Data.Items[0].SpecBody != "checkout two" {
				t.Fatalf("second checkout manifest: %+v", otherManifest.Data)
			}
			outside := filepath.Join(t.TempDir(), "manifest.json")
			_ = os.WriteFile(outside, []byte(manifest), 0600)
			var explicit client.ArtifactMutation[client.SpecImportData]
			call("spec_import", map[string]any{"file": outside}, &explicit)
			if explicit.Data.Artifact.ArtifactID == id {
				t.Fatal("explicit second source reused original artifact")
			}
		})
	}
}
