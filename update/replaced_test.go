package update

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWaitReplaced(t *testing.T) {
	replace := func(t *testing.T, path string) {
		next := path + ".new"
		if err := os.WriteFile(next, []byte("new"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(next, path); err != nil {
			t.Fatal(err)
		}
	}
	tests := []struct {
		name   string
		change func(t *testing.T, path string)
		want   bool
	}{
		{name: "replaced binary", change: replace, want: true},
		{name: "unchanged binary", change: func(*testing.T, string) {}, want: false},
		{name: "rewritten in place", change: func(t *testing.T, path string) {
			if err := os.WriteFile(path, []byte("same file"), 0o700); err != nil {
				t.Fatal(err)
			}
		}, want: false},
		{name: "removed binary", change: func(t *testing.T, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "amux")
			if err := os.WriteFile(path, []byte("old"), 0o700); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			defer cancel()
			got := make(chan bool, 1)
			go func() { got <- WaitReplaced(ctx, path, 10*time.Millisecond) }()
			time.Sleep(30 * time.Millisecond)
			tt.change(t, path)
			if got := <-got; got != tt.want {
				t.Errorf("WaitReplaced(%s)\n Recv: %#v\n Want %#v", tt.name, got, tt.want)
			}
		})
	}
}
