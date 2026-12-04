//go:build !windows

package gateway

import "os/exec"

func prepareProcess(*exec.Cmd) {}
