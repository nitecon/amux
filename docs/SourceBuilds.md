# Build from source

Use Go 1.26.12 or newer and run the commands from the repository root. The desktop uses Fyne and requires a C compiler and platform graphics dependencies. See the [packaging workflow](../.github/workflows/go-packaging.yml) for the Linux packages and Windows UCRT64 compiler used in CI. On macOS, install the Xcode command-line tools.

## Build and run

```sh
make build
./bin/amux
```

On Windows, use `bin\amux.exe`. It is built without a console window. Its icon comes from `cmd/amux_windows_amd64.syso`; after changing `assets/icons/amux.ico`, regenerate it with `go run github.com/akavel/rsrc@v0.10.2 -arch amd64 -ico assets/icons/amux.ico -o cmd/amux_windows_amd64.syso`.

- `make cli` builds the display-free CLI for a server or headless worker.
- `make desktop` builds the single `amux` binary that runs the desktop, server, and client.

Parity tests can fetch the historical executables with
`go run ./cmd/amux-release tools --target TARGET --output target/bundled`.

## Cross-build binaries

On macOS, install Docker and MinGW-w64 or Zig, then run `make binaries` or `./scripts/build-binaries.sh`. The script writes the macOS Apple Silicon, Linux x86-64, and Windows x86-64 binary pairs to `bin/`. Linux binaries use `.bin` and Windows binaries use `.exe`. Set `WINDOWS_CC` to select a different Windows cross-compiler.

See [gateway deployment](../deploy/README.md) for server configuration and [app updates](updates.md) for release packaging.
