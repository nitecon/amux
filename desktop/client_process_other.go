//go:build desktop && !unix && !windows

package desktop

import "os/exec"

func hideClientWindow(*exec.Cmd) {}
