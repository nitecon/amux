//go:build windows

package tools

import "testing"

func TestLocalGraphNamespaceWindowsPaths(t *testing.T) {
	for _, tc := range []struct{ path, want string }{
		{`C:\Projects\Mixed`, `\\?\C:\Projects\Mixed`},
		{`\\server\Share\Mixed`, `\\?\UNC\server\Share\Mixed`},
	} {
		got, err := localGraphNamespace(tc.path)
		if err != nil || got != tc.want {
			t.Errorf("namespace(%q)=%q err=%v want=%q", tc.path, got, err, tc.want)
		}
	}
	for _, path := range []string{`relative`, `C:relative`, `\\.\PhysicalDrive0`, `\\?\C:\already-verbatim`} {
		if _, err := localGraphNamespace(path); err == nil {
			t.Errorf("accepted path %q", path)
		}
	}
}
