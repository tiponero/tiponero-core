# Agent Instructions: tiponero-core

Tiponero is a self-hosted Monero payment engine. The repository builds one Go binary with an embedded SQLite database, templ templates, HTMX, Alpine.js, and Tailwind CSS. CGO is required for `go-sqlite3`.

## Start Here

- `README.md`: features, configuration, API.
- `docs/README.md` and the documents next to it: system architecture, data model, flows.
- The Go source is the source of truth. Update the documents when behavior changes.
- The published site lives in `../tiponero-docs`. Its architecture pages describe the same system. Update the matching page too.

## Layout

| Path | Contents |
|---|---|
| `cmd/tiponero/` | Entry point, wiring, graceful shutdown |
| `internal/config/` | Environment variables and defaults |
| `internal/database/` | SQLite schema, models, startup migrations, repositories |
| `internal/monero/` | Wallet RPC client (JSON-RPC 2.0, digest auth) |
| `internal/auth/` | Passwords, sessions, middleware, TOTP, API keys |
| `internal/services/` | Payment monitor, fiat price, QR codes, badges, notifications |
| `internal/handlers/` | Chi router, admin, widget, and REST handlers |
| `internal/views/` | templ templates (`layouts/`, `admin/`, `widget/`, `components/`) |
| `static/` | Embedded CSS, JS, images |
| `tools/go.mod` | Tool versions: templ, air, golangci-lint |
| `vendor/` | Committed Go dependencies |
| `docs/` | System documents, also published on the docs site |

## Commands

| Task | Command |
|---|---|
| Build | `make build` |
| Generate templates | `make generate` |
| Compile CSS | `make css` |
| Run tests | `go test ./...` |
| Lint | `make lint` |
| Hot reload | `make dev` |
| Clean | `make clean` |
| Dev shell | `nix develop` |

- Set `CGO_ENABLED=1`. Without it, `go-sqlite3` does not compile.
- The Makefile resolves templ, air, and golangci-lint from `tools/go.mod` with `cd tools && go tool -n <name>`. Do not depend on a global tool binary.
- `make css` uses `tailwindcss` from `PATH`. Without one, the Makefile downloads the pinned standalone binary (v3.4.19) into `bin/`.

## Generated Files

- `internal/views/**/*_templ.go` come from the `.templ` files. Never edit them by hand. Change the `.templ` file, run `make generate`, and commit both files together.
- `static/css/output.css` comes from Tailwind. Tailwind scans `internal/views/**/*.templ` (see `tailwind.config.mjs`). After a class change, run `make css` and commit the output with the template.
- Generated files are committed. The Nix derivation and the Docker build run the generators again.

## Toolchain Invariants

### templ

The templ CLI in `tools/go.mod` and the `github.com/a-h/templ` module in `go.mod` must have the same version. A mismatch stops the build with an error such as `undefined: templ.ResolveAttributeValue`.

- Check both: `go list -m github.com/a-h/templ` and `go -C tools list -m github.com/a-h/templ`.
- Bump both modules, regenerate the templates, and refresh `vendor/` in one commit.
- Do not add a fixed install such as `go install github.com/a-h/templ/cmd/templ@v0.3.1020` to the Dockerfile or a script. `Dockerfile` runs `go -C tools tool templ generate`.
- Full procedure: `../tiponero-docs/docs/development/templ-toolchain.md`.

### Vendor

- `vendor/` is committed, and `flake.nix` sets `vendorHash = null`. After a change to `go.mod` or `go.sum`, run:

  ```bash
  GOFLAGS=-mod=mod go mod tidy
  GOFLAGS=-mod=mod go mod vendor
  ```

  Commit `go.mod`, `go.sum`, and `vendor/` together.
- `GOFLAGS=-mod=mod` is necessary while `vendor/` exists. Go otherwise uses vendor mode and refuses module changes.

### Nix

- Keep `env.CGO_ENABLED = "1"`, `mainProgram = "tiponero"`, and `subPackages = [ "cmd/tiponero" ]`.
- `nativeBuildInputs` takes templ from nixpkgs. A nixpkgs update can move the CLI ahead of `go.mod`.
- Test the exact derivation a consumer builds:

  ```bash
  nix build --option sandbox false --override-input nixpkgs github:nixos/nixpkgs/<rev> .#default
  ```

  `--option sandbox false` is necessary on an unprivileged LXC host.

## Tests

- `go test ./...` runs the full suite. Tests use `httptest` and temporary SQLite files, so they need no external service.
- Add a test for each behavior change. Do not delete or skip a test to get a green run.

## Behavior Notes

- Environment variables are read in `internal/config/config.go`. Do not rename or remove one without updating `../tiponero-docs/docs/configuration/environment.md`.
- Transaction status values live in `internal/database/models.go`. They appear in the API, the UI, and the docs.
- Schema changes: `internal/database/sqlite.go` creates tables with `CREATE TABLE IF NOT EXISTS` and applies idempotent `ALTER TABLE` migrations at startup. A new column needs a path for existing databases; follow `migrate()` there.

## Before a Commit

1. Run `make generate` when a `.templ` file changed, and stage the `*_templ.go` files.
2. Run `make css` when a template or a Tailwind class changed, and stage `static/css/output.css`.
3. Run `go test ./...`.
4. Run `make lint`.
5. Run `go build ./...`.
6. Update `docs/` and the matching page in `../tiponero-docs` when behavior, configuration, or the schema changes.
