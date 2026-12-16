package mcp

import (
	"context"
	"fmt"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func bundledToolFileName(binary string) string {
	if runtime.GOOS == "windows" {
		return binary + ".exe"
	}
	return binary
}

func TestMain(m *testing.M) {
	if os.Getenv("AMUX_MCP_PROCESS_TEST") == "1" && len(os.Args) == 4 && os.Args[1] == "mcp" && os.Args[2] == "--directory" {
		if err := Start(context.Background(), &sdk.StdioTransport{}, Binding{Directory: &os.Args[3]}); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	if os.Getenv("AMUX_BUNDLED_RUNNER_FIXTURE") == "1" {
		switch filepath.Base(os.Args[0]) {
		case "memory", "memory.exe", "agent-tools", "agent-tools.exe":
			if marker := os.Getenv("AMUX_BUNDLED_RUNNER_FIXTURE_MARKER"); marker != "" {
				if err := os.WriteFile(marker, []byte("legacy helper invoked"), 0600); err != nil {
					os.Exit(2)
				}
			}
			os.Exit(1)
		}
	}
	os.Exit(m.Run())
}
