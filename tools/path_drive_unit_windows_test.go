//go:build windows

package tools

import (
	"strings"
	"testing"
)

func TestDriveRelativeBaseFromEnvironment(t *testing.T) {
	for _, volume := range []string{"1:", "::", "X", "\\\\server\\share"} {
		if _, err := driveRelativeBase(volume, nil); err == nil {
			t.Fatalf("invalid drive volume %q accepted", volume)
		}
	}
	for _, tc := range []struct {
		name string
		env  []string
		want string
		bad  bool
	}{
		{"absent", nil, `X:\`, false},
		{"valid", []string{`=x:=X:\one\..\target`}, `X:\one\..\target`, false},
		{"last wins", []string{`=X:=X:\first`, `=x:=X:\last`}, `X:\last`, false},
		{"empty", []string{`=X:=`}, "", true},
		{"missing separator", []string{`=X:`}, "", true},
		{"invalid separator", []string{`=X:broken`}, "", true},
		{"relative", []string{`=X:=X:relative`}, "", true},
		{"other drive", []string{`=X:=Y:\wrong`}, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := driveRelativeBase("X:", tc.env)
			if (err != nil) != tc.bad || !strings.EqualFold(got, tc.want) {
				t.Fatalf("base=%q err=%v, want %q bad=%v", got, err, tc.want, tc.bad)
			}
		})
	}
}
