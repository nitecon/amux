package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/controllers"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/update"
)

func TestUpdateReportsAreCommittedOnceAndVisibleFromTheGateway(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	directory := t.TempDir()
	settings := filepath.Join(directory, "server.yaml")
	if err := os.WriteFile(settings, []byte("database: unused.db\nauto-update: true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := config.LoadServer(settings); err != nil {
		t.Fatal(err)
	}
	store, err := storage.Open(ctx, filepath.Join(directory, "updates.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	builtins, err := NewGatewayFISM(store, 7, 7)
	if err != nil {
		t.Fatal(err)
	}
	ready, done := make(chan struct{}), make(chan error, 1)
	go func() { done <- builtins.Run(ctx, ready) }()
	<-ready
	handler, err := NewHandlerWithRemote(store, "update-secret", RemoteConfig{Context: ctx, Registry: builtins.Registry(), Forwarded: controllers.RemoteForwardedEvents()})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(handler)
	defer srv.Close()
	client, err := gatewayclient.New(srv.URL, "update-secret", srv.Client())
	if err != nil {
		t.Fatal(err)
	}

	if enabled, err := client.AutoUpdate(ctx); err != nil || !enabled {
		t.Fatalf("fleet auto update = %t, %v", enabled, err)
	}
	attempt := update.Report{ID: "0193e4a0-0000-7000-8000-000000000001", Operation: "0193e4a0-0000-7000-8000-0000000000aa", Role: "client", Hostname: "builder", Phase: update.PhaseAttempt, From: "v1.0.0", To: "v1.0.1"}
	restarted := attempt
	restarted.ID, restarted.Phase = "0193e4a0-0000-7000-8000-000000000002", update.PhaseRestarted
	// The retried delivery of one report is acknowledged without a second record.
	for _, report := range []update.Report{attempt, attempt, restarted} {
		if err := client.ReportUpdate(ctx, report); err != nil {
			t.Fatal(err)
		}
	}
	invalid := attempt
	invalid.ID, invalid.Phase = "0193e4a0-0000-7000-8000-000000000003", "paused"
	if err := client.ReportUpdate(ctx, invalid); err == nil {
		t.Fatal("accepted an unknown update phase")
	}

	var overview *update.Overview
	deadline := time.Now().Add(10 * time.Second)
	for {
		if overview, err = client.Updates(ctx); err != nil {
			t.Fatal(err)
		}
		if len(overview.Installations) == 1 && overview.Installations[0].Phase == update.PhaseRestarted {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("installation status not settled: %+v", overview)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !overview.AutoUpdate || len(overview.Events) != 2 || overview.Events[0].Phase != update.PhaseRestarted || overview.Events[1].Phase != update.PhaseAttempt {
		t.Fatalf("overview = %+v", overview)
	}
	if status := overview.Installations[0]; status.Hostname != "builder" || status.From != "v1.0.0" || status.To != "v1.0.1" || status.At == 0 {
		t.Fatalf("installation = %+v", status)
	}

	unauthorized, err := srv.Client().Post(srv.URL+"/v1/updates", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	unauthorized.Body.Close()
	if unauthorized.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated report status = %d", unauthorized.StatusCode)
	}
	cancel()
	<-done
}
