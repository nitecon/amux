package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	"github.com/nitecon/amux/storage"
)

func TestScheduleUpdateCommandChangesOnlyTheGivenFlags(t *testing.T) {
	file := filepath.Join(t.TempDir(), "specification.md")
	if err := os.WriteFile(file, []byte("Run from the file.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	saved := storage.TaskScheduleInput{Name: "hourly", Cron: "0 * * * *", Timezone: "UTC", Title: "Loop", Specification: "Run it.", Labels: []string{"os:linux"}, Hostname: "alpha"}
	edited := func(edit func(*storage.TaskScheduleInput)) storage.TaskScheduleInput {
		input := saved
		edit(&input)
		return input
	}
	tests := []struct {
		name    string
		args    []string
		want    storage.TaskScheduleInput
		wantErr string
	}{
		{name: "specification only", args: []string{"--specification", "Run it twice."},
			want: edited(func(input *storage.TaskScheduleInput) { input.Specification = "Run it twice." })},
		{name: "specification from a file", args: []string{"--specification-file", file},
			want: edited(func(input *storage.TaskScheduleInput) { input.Specification = "Run from the file." })},
		{name: "every field", args: []string{"--cron", "30 6 * * *", "--timezone", "America/New_York", "--title", "Morning", "--specification", "Other.", "--label", "os:windows", "--label", "sre", "--hostname", "beta"},
			want: storage.TaskScheduleInput{Name: "hourly", Cron: "30 6 * * *", Timezone: "America/New_York", Title: "Morning", Specification: "Other.", Labels: []string{"os:windows", "sre"}, Hostname: "beta"}},
		{name: "empty hostname returns to any machine", args: []string{"--hostname", ""},
			want: edited(func(input *storage.TaskScheduleInput) { input.Hostname = "" })},
		{name: "sole empty label removes the last label", args: []string{"--label", ""},
			want: edited(func(input *storage.TaskScheduleInput) { input.Labels = []string{} })},
		{name: "empty label beside another is rejected", args: []string{"--label", "", "--label", "sre"}, want: saved, wantErr: "400"},
		{name: "no change flags", want: saved, wantErr: "give at least one of"},
		{name: "both specification sources", args: []string{"--specification", "Inline.", "--specification-file", file}, want: saved, wantErr: "use either"},
		{name: "invalid cron", args: []string{"--cron", "every hour"}, want: saved, wantErr: "400"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			t.Setenv("AMUX_SCHEDULE_TEST_KEY", "private-key")
			for _, name := range []string{"AMUX_AGENT_SESSION_ID", "AMUX_AGENT_INSTANCE_ID", "AMUX_GATEWAY_PROJECT"} {
				t.Setenv(name, "")
			}
			store, err := storage.Open(t.Context(), filepath.Join(t.TempDir(), "gateway.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			if err = store.InsertProject(t.Context(), storage.Project{Ident: "alpha", ChannelName: "internal", RoomID: "fixture-room", Kind: "adhoc"}); err != nil {
				t.Fatal(err)
			}
			handler, err := gateway.NewHandler(store, "private-key")
			if err != nil {
				t.Fatal(err)
			}
			host := httptest.NewServer(handler)
			defer host.Close()
			defer handler.(interface{ ShutdownStreams(context.Context) error }).ShutdownStreams(context.Background())
			if err = config.SaveClient(filepath.Join(home, ".amux", "config.yaml"), config.Client{GatewayEndpoint: host.URL, APIKeyEnv: "AMUX_SCHEDULE_TEST_KEY"}); err != nil {
				t.Fatal(err)
			}
			if _, _, err := runTextCommand(t, []string{"schedule", "add", "--project", "alpha", "--name", "hourly", "--cron", "0 * * * *", "--title", "Loop",
				"--specification", "Run it.", "--label", "os:linux", "--hostname", "alpha"}, ""); err != nil {
				t.Fatalf("schedule add: %v", err)
			}
			_, _, err = runTextCommand(t, append([]string{"schedule", "update", "--project", "alpha", "--name", "hourly"}, tt.args...), "")
			if (tt.wantErr == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tt.wantErr)) {
				t.Errorf("schedule update %v\n Recv: %v\n Want error containing %q", tt.args, err, tt.wantErr)
			}
			out, _, err := runTextCommand(t, []string{"schedule", "list", "--project", "alpha"}, "")
			var listed []storage.TaskSchedule
			if err != nil || json.Unmarshal([]byte(out), &listed) != nil || len(listed) != 1 {
				t.Fatalf("schedule list: %q %v", out, err)
			}
			got := storage.TaskScheduleInput{Name: listed[0].Name, Cron: listed[0].Cron, Timezone: listed[0].Timezone, Title: listed[0].Title,
				Specification: listed[0].Specification, Labels: listed[0].Labels, Hostname: listed[0].Hostname}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("schedule list after update %v\n Recv: %+v\n Want %+v", tt.args, got, tt.want)
			}
		})
	}
}
