# Contributing

Start with the [source build guide](SourceBuilds.md) and read the [Go coding guidelines](CodingGuidelines.md) before changing application code. The guidelines describe the architecture, test requirements, and Git workflow.

Check your changes from the repository root:

```sh
go test -count=1 ./...
go vet ./...
```

Set `AMUX_INTEGRATION=1` to also run scenarios that exercise real Git, large file fixtures, or external processes: `AMUX_INTEGRATION=1 go test -count=1 -timeout 20m ./...`. On Windows, run `$env:AMUX_INTEGRATION = '1'; go test -p=1 -count=1 -timeout 20m ./...` in PowerShell. The packaging workflow runs unit tests only, so run these scenarios locally before pushing a change that touches Git, worktree, submission, or process handling. [Packaging workflow](../.github/workflows/go-packaging.yml)

Use `go test -race ./...` with a working C toolchain for race detection.

## Test file layout

Use `name_test.go` for `name.go` in the same directory. Put related
integration and regression tests in that file when the test package and
build constraints agree.

| Files | Reason to keep separate |
| --- | --- |
| [Client memory CRUD](../gateway/client/memories_integration_test.go), [client memory moves](../gateway/client/memory_move_integration_test.go) | External-package tests exercise the public client over HTTP. The matching files use internal client helpers. |
| [Memory import](../memory/import_stale_integration_test.go), [records](../memory/records_integration_test.go), [structured updates](../memory/update_structured_integration_test.go) | External-package tests use a real gateway. The matching files use internal memory types and helpers. |
| [Index validation](../tools/index_validation_test.go), [cleanup internals](../worktrees/cleanup_internal_test.go) | These tests need unexported types or helpers. The matching files exercise the public API from external test packages. |
| [Inference proof](../memory/inference_proof_test.go) | The `inferenceproof` tag gates the downloaded model and reference tests. |
| [Windows virtual drives](../mcp/virtual_drive_windows_test.go), [Windows graph paths](../tools/local_graph_windows_test.go), [Unix FIFOs](../tools/knowledge_fifo_unix_test.go), [Unix updater subprocess](../update/update_e2e_test.go) | These tests require platform-specific filesystem or process behavior. The ordinary tests build on other platforms. |
| [Review scheduling](../gateway/client/review_scheduling_integration_test.go) | This suite exercises the gateway scheduler through the client and can use a built gateway subprocess. |
| [Router reclaim](../storage/router_reclaim_integration_test.go), [router runtime](../storage/router_runtime_integration_test.go), [task read/reclaim](../storage/task_read_reclaim_contract_test.go) | These fixtures exercise controller ordering, the state machine, and the SQLite journal together. The task-read test also starts the gateway from an external storage test package. |
| [Bundled binary contracts](../mcp/bundled_version_contract_test.go), [reference fixtures](../tools/reference_test.go) | The first exercises pinned binaries over CLI and stdio. The second provides isolated environments used by reference tests across the tools package. |

For rebuild work, see the [parity status](parity-status.md) and [behavioral test inventory](go-parity.json).
