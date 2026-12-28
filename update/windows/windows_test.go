//go:build windows

package windows

import "testing"

func TestWithoutPathEntry(t *testing.T) {
	tests := []struct {
		name, path, dir, want string
	}{
		{name: "removes the entry", path: `C:\a;C:\Programs\amux;C:\b`, dir: `C:\Programs\amux`, want: `C:\a;C:\b`},
		{name: "ignores case and a trailing separator", path: `C:\a;c:\programs\AMUX\`, dir: `C:\Programs\amux`, want: `C:\a`},
		{name: "leaves other entries untouched", path: `C:\a;%USERPROFILE%\bin`, dir: `C:\Programs\amux`, want: `C:\a;%USERPROFILE%\bin`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := withoutPathEntry(tt.path, tt.dir); got != tt.want {
				t.Errorf("withoutPathEntry(%q, %q)\n Recv: %#v\n Want %#v", tt.path, tt.dir, got, tt.want)
			}
		})
	}
}
