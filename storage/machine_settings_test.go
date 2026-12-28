package storage

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/nitecon/amux/auth"
	"github.com/nitecon/amux/worker/identity/agent"
)

// machineSession returns a stable task session for machine tests.
func machineSession(n int) agent.Origin {
	return agent.Origin{SessionID: fmt.Sprintf("%08d-0000-4000-8000-000000000000", n), InstanceID: fmt.Sprintf("%08d-1111-4111-8111-111111111111", n), Provider: "codex", OS: "linux"}
}

// markChatSession records a session as the session of a chat agent.
func markChatSession(t *testing.T, s *Store, project string, origin agent.Origin) {
	t.Helper()
	ctx := context.Background()
	if _, err := s.db.ExecContext(ctx, `INSERT INTO amux_agents(id,display_name,machine_id,project_ident,provider,slot,chat) VALUES(?,?,?,?,?,0,1)`,
		"chat-"+origin.SessionID, "Chat", "machine-"+origin.SessionID, project, origin.Provider); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO amux_agent_sessions(project_ident,session_id,agent_id) VALUES(?,?,?)`, project, origin.SessionID, "chat-"+origin.SessionID); err != nil {
		t.Fatal(err)
	}
}

func TestSetMachineSettingsValidatesTheList(t *testing.T) {
	tests := []struct {
		name    string
		input   []MachineSetting
		want    []MachineSetting
		wantErr bool
	}{
		{name: "ordered list is kept", input: []MachineSetting{{" beta ", 3}, {"alpha", 1000}}, want: []MachineSetting{{"beta", 3}, {"alpha", 1000}}},
		{name: "empty list", input: nil, want: []MachineSetting{}},
		{name: "duplicate hostname ignoring case", input: []MachineSetting{{"alpha", 1}, {"ALPHA", 2}}, wantErr: true},
		{name: "limit below one", input: []MachineSetting{{"alpha", 0}}, wantErr: true},
		{name: "limit above one thousand", input: []MachineSetting{{"alpha", 1001}}, wantErr: true},
		{name: "empty hostname", input: []MachineSetting{{"  ", 5}}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := testStore(t)
			ctx := context.Background()
			_, err := s.SetMachineSettings(ctx, tt.input)
			if (err != nil) != tt.wantErr || (err != nil && !errors.Is(err, ErrMachineSettingInput)) {
				t.Fatalf("SetMachineSettings(%+v)\n Recv: %#v\n Want error: %#v", tt.input, err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			got, err := s.MachineSettings(ctx)
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Errorf("MachineSettings()\n Recv: %#v, %v\n Want %#v", got, err, tt.want)
			}
		})
	}
}

func TestLowerMachineTaskAgentLimitOnlyLowersTheCallersMachine(t *testing.T) {
	saved := []MachineSetting{{"alpha", 10}, {"beta", 20}}
	tests := []struct {
		name     string
		enrolled string
		hostname string
		limit    int
		want     MachineSetting
		wantList []MachineSetting
		wantErr  error
	}{
		{name: "lowers a listed machine", hostname: "ALPHA", limit: 4, want: MachineSetting{"alpha", 4}, wantList: []MachineSetting{{"alpha", 4}, {"beta", 20}}},
		{name: "never raises", hostname: "alpha", limit: 30, want: MachineSetting{"alpha", 10}, wantList: saved},
		{name: "appends an unlisted machine", hostname: "gamma", limit: 7, want: MachineSetting{"gamma", 7}, wantList: []MachineSetting{{"alpha", 10}, {"beta", 20}, {"gamma", 7}}},
		{name: "unlisted machine keeps the default", hostname: "gamma", limit: 80, want: MachineSetting{"gamma", DefaultMaxTaskAgents}, wantList: saved},
		{name: "rejects a limit below one", hostname: "alpha", limit: 0, wantList: saved, wantErr: ErrMachineSettingInput},
		{name: "enrolled machine lowers its own hostname", enrolled: "machine-alpha", hostname: "Alpha", limit: 2, want: MachineSetting{"alpha", 2}, wantList: []MachineSetting{{"alpha", 2}, {"beta", 20}}},
		{name: "enrolled machine cannot lower another hostname", enrolled: "machine-alpha", hostname: "beta", limit: 2, wantList: saved, wantErr: ErrTaskOwnership},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := taskStore(t)
			ctx := context.Background()
			if _, err := s.SetMachineSettings(ctx, saved); err != nil {
				t.Fatal(err)
			}
			// machine-alpha has one agent that reported presence as "alpha".
			origin := machineSession(1)
			host := "alpha"
			if _, err := s.db.ExecContext(ctx, `INSERT INTO amux_agents(id,display_name,machine_id,project_ident,provider,slot) VALUES('agent-alpha','Alpha','machine-alpha','tasks','codex',0)`); err != nil {
				t.Fatal(err)
			}
			reportAssignmentPresence(t, s, time.UnixMilli(1_800_000_000_000), "alpha", 1, PresenceAgent{ProjectIdent: "tasks", Origin: origin, Hostname: &host, AgentID: ptr("agent-alpha")})
			if tt.enrolled != "" {
				ctx = auth.WithEnrolledMachine(ctx, tt.enrolled)
			}
			got, err := s.LowerMachineTaskAgentLimit(ctx, tt.hostname, tt.limit)
			if !errors.Is(err, tt.wantErr) || (err == nil && got != tt.want) {
				t.Errorf("LowerMachineTaskAgentLimit(%q, %d)\n Recv: %#v, %v\n Want %#v, %v", tt.hostname, tt.limit, got, err, tt.want, tt.wantErr)
			}
			list, err := s.MachineSettings(context.Background())
			if err != nil || !reflect.DeepEqual(list, tt.wantList) {
				t.Errorf("MachineSettings()\n Recv: %#v, %v\n Want %#v", list, err, tt.wantList)
			}
		})
	}
}

func TestMachinePolicyRanksLimitsAndCountsRunningTaskAgents(t *testing.T) {
	s := taskStore(t)
	ctx := context.Background()
	now := time.UnixMilli(1_800_000_000_000)
	if err := s.InsertProject(ctx, fixtureProject("other")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetMachineSettings(ctx, []MachineSetting{{"Alpha", 3}, {"beta", 1}}); err != nil {
		t.Fatal(err)
	}
	// alpha runs one task in each project, beta one, and a chat agent on
	// gamma holds a task that must not count.
	owners := []struct {
		project, host string
		session       int
		chat          bool
	}{{"tasks", "alpha", 1, false}, {"other", "ALPHA", 2, false}, {"tasks", "beta", 3, false}, {"tasks", "gamma", 4, true}}
	for i, owner := range owners {
		origin := machineSession(owner.session)
		host := owner.host
		reportAssignmentPresence(t, s, now, fmt.Sprintf("source-%d", i), 1, PresenceAgent{ProjectIdent: owner.project, Origin: origin, Hostname: &host, Busy: true})
		task, err := s.InsertTask(ctx, TaskInsert{Project: owner.project, Title: "Running", Reporter: "fixture"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.ExecContext(ctx, `UPDATE tasks SET status='in_progress',owner_agent_id=?1,owner_origin_json=json_object('session_id',?1,'instance_id',?2,'provider','codex','os','linux') WHERE id=?3`,
			origin.SessionID, origin.InstanceID, task.ID); err != nil {
			t.Fatal(err)
		}
		if owner.chat {
			markChatSession(t, s, owner.project, origin)
		}
	}
	policy, err := readMachinePolicy(ctx, s.db)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name                       string
		hostname                   *string
		rank, limit, free, running int
	}{
		{name: "first listed machine across projects", hostname: ptr("alpha"), rank: 0, limit: 3, free: 1, running: 2},
		{name: "listed machine at its limit", hostname: ptr("BETA"), rank: 1, limit: 1, free: 0, running: 1},
		{name: "unlisted machine with only a chat agent", hostname: ptr("gamma"), rank: 2, limit: DefaultMaxTaskAgents, free: DefaultMaxTaskAgents, running: 0},
		{name: "unknown machine", hostname: ptr("delta"), rank: 2, limit: DefaultMaxTaskAgents, free: DefaultMaxTaskAgents, running: 0},
		{name: "session without a hostname is never limited", hostname: nil, rank: 2, limit: DefaultMaxTaskAgents, free: DefaultMaxTaskAgents, running: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := [4]int{policy.rank(tt.hostname), policy.limit(tt.hostname), policy.free(tt.hostname), policy.running[machineKey(tt.hostname)]}
			want := [4]int{tt.rank, tt.limit, tt.free, tt.running}
			if got != want {
				t.Errorf("policy rank, limit, free, running\n Recv: %#v\n Want %#v", got, want)
			}
		})
	}
}

func TestKnownMachineHostnamesListsPresenceAndCheckouts(t *testing.T) {
	tests := []struct {
		name      string
		presence  []string
		checkouts []string
		want      []string
	}{
		{name: "nothing known", want: []string{}},
		{name: "presence and checkouts without duplicates", presence: []string{"beta", "Alpha"}, checkouts: []string{"alpha", "gamma"}, want: []string{"Alpha", "beta", "gamma"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := taskStore(t)
			ctx := context.Background()
			now := time.UnixMilli(1_800_000_000_000)
			for i, host := range tt.presence {
				reportAssignmentPresence(t, s, now, "source-"+host, 1, PresenceAgent{ProjectIdent: "tasks", Origin: machineSession(i + 1), Hostname: &host})
			}
			for _, host := range tt.checkouts {
				if err := s.ReportMachineCheckouts(ctx, MachineCheckoutReport{Hostname: host, Checkouts: []CheckoutReportItem{{Project: "tasks"}}}, now); err != nil {
					t.Fatal(err)
				}
			}
			got, err := s.KnownMachineHostnames(ctx)
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Errorf("KnownMachineHostnames()\n Recv: %#v, %v\n Want %#v", got, err, tt.want)
			}
		})
	}
}
