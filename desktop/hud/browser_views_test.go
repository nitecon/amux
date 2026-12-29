package hud

import "testing"

func TestGatewayReleaseFormatsTheVersionForTheHeader(t *testing.T) {
	tests := []struct {
		name    string
		release string
		want    string
	}{
		{name: "tagged release", release: "0.18.10", want: " v0.18.10"},
		{name: "source build", release: "source", want: " source"},
		{name: "gateway that reports no version", release: "", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := gatewayRelease(tt.release); got != tt.want {
				t.Errorf("gatewayRelease(%q)\n Recv: %#v\n Want %#v", tt.release, got, tt.want)
			}
		})
	}
}
