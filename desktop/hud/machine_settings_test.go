package hud

import (
	"reflect"
	"testing"

	"github.com/nitecon/amux/storage"
)

func TestMachineRows(t *testing.T) {
	tests := []struct {
		name  string
		saved []storage.MachineSetting
		known []string
		want  []machineRow
	}{
		{name: "nothing known", want: []machineRow{}},
		{name: "saved order is kept", saved: []storage.MachineSetting{{Hostname: "beta", MaxTaskAgents: 3}, {Hostname: "alpha", MaxTaskAgents: 9}},
			want: []machineRow{{"beta", "3"}, {"alpha", "9"}}},
		{name: "known machines follow with the default limit", saved: []storage.MachineSetting{{Hostname: "beta", MaxTaskAgents: 3}}, known: []string{"alpha", "BETA", "gamma", ""},
			want: []machineRow{{"beta", "3"}, {"alpha", "50"}, {"gamma", "50"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := machineRows(tt.saved, tt.known); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("machineRows(%v, %v)\n Recv: %#v\n Want %#v", tt.saved, tt.known, got, tt.want)
			}
		})
	}
}

func TestMoveMachineRow(t *testing.T) {
	rows := []machineRow{{"alpha", "1"}, {"beta", "2"}, {"gamma", "3"}}
	tests := []struct {
		name         string
		index, delta int
		want         []machineRow
	}{
		{name: "move up", index: 1, delta: -1, want: []machineRow{{"beta", "2"}, {"alpha", "1"}, {"gamma", "3"}}},
		{name: "move down", index: 1, delta: 1, want: []machineRow{{"alpha", "1"}, {"gamma", "3"}, {"beta", "2"}}},
		{name: "first row cannot move up", index: 0, delta: -1, want: rows},
		{name: "last row cannot move down", index: 2, delta: 1, want: rows},
		{name: "unknown row", index: 7, delta: -1, want: rows},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := moveMachineRow(rows, tt.index, tt.delta)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("moveMachineRow(%d, %d)\n Recv: %#v\n Want %#v", tt.index, tt.delta, got, tt.want)
			}
			if rows[0].Hostname != "alpha" || rows[1].Hostname != "beta" || rows[2].Hostname != "gamma" {
				t.Errorf("moveMachineRow(%d, %d) changed its input\n Recv: %#v\n Want unchanged", tt.index, tt.delta, rows)
			}
		})
	}
}

func TestMachineSettingsFromRows(t *testing.T) {
	tests := []struct {
		name    string
		rows    []machineRow
		want    []storage.MachineSetting
		wantErr bool
	}{
		{name: "rows in display order", rows: []machineRow{{"beta", " 3 "}, {"alpha", "1000"}},
			want: []storage.MachineSetting{{Hostname: "beta", MaxTaskAgents: 3}, {Hostname: "alpha", MaxTaskAgents: 1000}}},
		{name: "empty list", rows: nil, want: []storage.MachineSetting{}},
		{name: "limit is not a number", rows: []machineRow{{"alpha", "many"}}, wantErr: true},
		{name: "limit below one", rows: []machineRow{{"alpha", "0"}}, wantErr: true},
		{name: "limit above one thousand", rows: []machineRow{{"alpha", "1001"}}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := machineSettingsFromRows(tt.rows)
			if (err != nil) != tt.wantErr || (err == nil && !reflect.DeepEqual(got, tt.want)) {
				t.Errorf("machineSettingsFromRows(%v)\n Recv: %#v, %v\n Want %#v, error %v", tt.rows, got, err, tt.want, tt.wantErr)
			}
		})
	}
}
