# Engineering rules

- Keep code changes inside this repository. Delegate changes owned by another project to that project.
- Keep changes simple and scoped. Check whether an existing package, interface, or API can solve the problem before adding one. When you find duplication outside the current scope, file a focused follow-up.
- Add compatibility paths or migrations only after discussing them with the user.
- Keep release tags in `vMAJOR.MINOR.PATCH` format and retain existing tags. Diagnose intermittent integration failures before making another commit.
- Use Go and shell tooling for repository work. Do not use Python.

# Release instructions

When there is a request for a release a tag must be created and pushed.  All integration / tests should be completed as part of merging to main, therefor a tag will not require integration testing, all PR's should have already completed testing and documentation updates and there is no reason to retest once it landed on main.

# Go structure and startup

- Use clearly named packages outside `internal/` and avoid stuttering names. Put the public entry point in `<package>/<package>.go` by default. The CLI uses `cmd/main.go` and the provider interface and registry live in `providers/provider.go`.
- Keep persistence in `storage/`, limited to saving and loading data (CRUD). Domain decisions, parsing, ranking, and runtime orchestration belong in the owning packages.
- Define commands with urfave/cli v3 under `cmd`. Commands parse invocation arguments, load configuration as needed, and call the owning package's entry point. Use zerolog for application logging. The cmd/ package is for command line routing there should not be any application logic within this package.
- Keep function inputs unambiguous. The owning package reads active configuration from `config` and environment values with `os.Getenv`. Callers pass inputs they own, such as context, streams, or a typed session binding.  All config must be done as part of config package... No other package may load config or use os. package to get config details.

# Configuration

- Keep client and server settings separate. Use `config.Get()` for client settings and `config.GetServer()` for server settings. Protect publication with separate mutexes and treat returned maps, slices, and pointed-to values as read-only.
- Apply settings changes by writing the file first, then calling the same loader used at startup. The loader reads and validates before publishing under its mutex. A failed load returns the error and preserves the active settings. Keep getters free of deep copies.
- Keep server runtime settings in YAML. Start the server with `amux server --config PATH` and let `gateway.Start` read the active settings.
- Desktop, headless clients, and stdio MCP use `$HOME/.amux/config.yaml` for gateway connectivity. Keep machine-specific settings in `$HOME/.amux/device.yaml`. Load fleet policy from the gateway's authenticated API and apply device-local limits.

# State machine

- `fism` is the gateway’s finite state machine. Register transition logic in `controllers/`. A controller can subscribe to multiple event types, and an event type can have multiple controllers. Declare a dependency when one controller needs another’s outcome.
- Keep accepted inputs, complete domain state, and committed outcomes in SQLite. Commit accepted input before acknowledging it. Keep intermediate phases, controller progress, and retry timing in Go. Guard final writes with the relevant state or revision and acknowledge the accepted input only after settlement.
- `fism` selects the active controllers for each event and dispatches them through the shared `queues` manager. Independent controllers run concurrently. Go channels report outcomes, and `fism` waits for required controllers before advancing. If the final SQLite write fails, retry the write with the outcome already in memory.
- On restart, start a fresh pass from durable accepted input and current domain state. Use stable operation identities so a controller can recognize an effect that already happened. The current registry handles events emitted by the new pass. Subscriptions never backfill controller history.
- Keep WebSocket publication and consumer cursors independent of controller execution. A reconnecting client may resume its stream from its cursor. Controller recovery is driven by accepted domain inputs.

See the [state machine design](docs/StateMachine.md) for implementation details.

# MCP and providers

- Keep stdio MCP serving and tool registration in `mcp`. Initialize the official MCP Go SDK transport from `cmd`. MCP arguments carry session-specific values. MCP reads the same home configuration as the client.
- Keep provider code under `providers/`. Register each provider in `providers/provider.go` and use the shared `Provider` and `Session` interfaces. Keep protocol details in each adapter and shared process and RPC code in `providers/process` and `providers/rpc`.
- For Go changes, run both `go build ./...` and the relevant tests. Compile affected build-tag variants and verify packaging when moving packages that the build depends on.

# Global Requirements
- Do not create new packages or sub packages unless it has been approved by the user.  Each package must be modular and self contained without depending on another for logic.
- Use interfaces for classes whenever possible so we can properly sub class and abstract functionality as such focus on using Reader/Writer pattern.
- Do not create several tests files for a single package.  The test files must match go files directly.
- Test files must match the actual go files there should not be _test.go files which do not match, if you see some in the package you are working on fix it.  Also fix tests doesn't use table driven tests unless it's absolutely required.

# Testing
- Run local tests with `AMUX_INTEGRATION=1` (`AMUX_INTEGRATION=1 go test -count=1 -timeout 20m ./...`) so the scenarios that use real Git, large file fixtures, and external processes are covered before every push.
- GitHub runs unit tests only. Never set `AMUX_INTEGRATION` in a workflow or in any committed file that would enable those scenarios on GitHub.
- Use table driven tests unless it is not possible, ensure using the following structure with logging:
```go
func TestAdd(t *testing.T) {
	tests := []struct {
		name string
		a, b int
		want int
	}{
		{name: "positive numbers", a: 2, b: 3, want: 5},
		{name: "negative numbers", a: -2, b: -3, want: -5},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Add(tt.a, tt.b); got != tt.want {
				t.Errorf("Add(%d, %d)\n Recv: %#v\n Want %#v", tt.a, tt.b, got, tt.want)
			}
		})
	}
}
``` 