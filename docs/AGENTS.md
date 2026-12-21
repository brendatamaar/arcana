# AGENTS.md (Detailed Reference)

Detailed technical reference for AI coding agents working in this repository. For the active phased workflow, skill usage, and concise rules, read root [`AGENTS.md`](../AGENTS.md) first.

## What this project is

**Arcana** is a self-hosted, open-source sandbox orchestrator for AI agents, written in Go. It turns a Linux host with Docker (and optional `containerd` / Firecracker drivers) into a service that creates isolated sandboxes (gVisor by default), runs commands with streamed output, transfers files, enforces resource and network limits, and supports snapshots, forks, an MCP server, SDKs, and an embedded React web dashboard. Users install and operate it themselves.

**Direction (ADR 0011):** run coding agents in a sandbox, under your rules, and only let verified changes out. New work is a policy file and a standalone verification gate (PRD §7.15 to §7.17, invariants in PRD §19). The containerd and Firecracker drivers, Helm, the dashboard, the SDKs, the warm pool and snapshots are frozen: bug and security fixes only, and regenerating generated code is not new work.

## Source of truth

| File | Role |
|---|---|
| `AGENTS.md` (root) | Active phased workflow, concise commands, and non-negotiable rules. |
| `docs/PRD.md` | What to build and why. Requirement IDs (`FR-…`, `NFR-…`, `ESC-…`) and invariant IDs (`INV-…`, PRD §19) are referenced everywhere and never reused. |
| `docs/PLAN.md` | Phase table, architecture overview, phase details, and handoff notes. |
| `docs/DECISIONS.md` | Concise log of technical decisions (links to detailed ADRs in `docs/decisions/`). |
| `docs/AGENTS.md` | This file: detailed commands, repo layout, Go/frontend conventions, full security rules, testing, and approved dependencies. |

If these documents conflict, **stop**, note the conflict, and ask. Never resolve a conflict by weakening a security requirement.

**Stop and ask** instead of guessing when:

- a phase DoD or acceptance criterion cannot be met as written;
- a change would relax any default in PRD §12 (security) or §8.1;
- a new dependency outside the approved list is needed;
- a spike or verification result contradicts the PRD;
- you would need to change the public API shape in a way not described in PRD §10.

## Commands

| Command | Purpose |
|---|---|
| `make build` | Build `sbx-exec` then `arcana` into `bin/` (`CGO_ENABLED=0`); embeds the dashboard only if `make web` ran |
| `make test` | Unit tests with `-race` |
| `make test-integration` | Tests with build tag `integration` (needs Docker) |
| `make test-upgrade` | The latest release, then this tree, on one `data_dir` (real Docker and runsc, about 10 minutes). Run it before every release; `FROM=0.3.0` names another version |
| `make test-escape` | Escape suite with build tag `escape` (needs Docker; meaningful only with runsc; `ARCANA_ESCAPE_RUNTIME=runc` is a comparison mode that proves nothing) |
| `make lint` | `golangci-lint run` |
| `make generate` | Run `oapi-codegen` and `sqlc` |
| `make verify-generated` | Fail if generated code is stale |
| `make check` | `verify-generated` + `lint` + `cleanup-check` + `test` — must pass before every commit |
| `make cleanup-check` | Fail if a script, workflow or test removes Docker resources with a filter wider than one installation |
| `make helm-e2e` | The Helm chart on a throwaway kind cluster (needs docker, kind, kubectl, helm). Removes only its own resources; **never run the version of v0.4.0 or older on a host with a real Arcana**, it removes the sandboxes of every installation |
| `make templates` | Build template images locally (from Phase 2) |
| `make web` | Build the React dashboard into `internal/webui/dist/` (from v0.3; needs Node LTS + pnpm) |
| `make build-all` | `web` then `build`: a binary with the dashboard embedded |
| `make web-dev` | Vite dev server with hot reload, proxying `/v1` to a local Arcana |
| `make web-generate` | Regenerate dashboard API types from `api/openapi.yaml` |
| `make web-check` | Dashboard lint, typecheck, unit tests, and generated-types freshness |
| `make web-e2e` | Playwright smoke test against a running Arcana |
| `make sdk-generate` | Regenerate the Python and TypeScript SDK layers from `api/openapi.yaml` (needs pnpm and `openapi-python-client` on PATH) |
| `make sdk-verify-generated` | Fail if generated SDK code is stale (stage generated files first to check uncommitted work) |
| `make sdk-test` | Both SDKs' unit tests plus live tests against a throwaway Arcana (`make build` and a `base` template image first) |
| `go run ./cmd/arcana doctor` | Check the host |
| `go run ./cmd/arcana serve --config deploy/config.example.yaml` | Run locally |

## Repository layout

```text
cmd/
  arcana/              main binary, Cobra commands
  sbx-exec/            in-sandbox exec helper (stdlib only)
  envd/                in-sandbox gRPC daemon (stretch)
  arcana-init/         PID 1 inside Firecracker guests (stretch)
internal/
  api/                 HTTP server, handlers, middleware
    gen/               GENERATED by oapi-codegen — do not edit
  apierr/              API error codes and envelope
  audit/               audit writer and pruning            (v0.2)
  auth/                API keys and auth middleware
  config/              configuration loading and validation
  doctor/              host checks
  envd/                in-sandbox daemon: gRPC server and transports (stretch)
    envdpb/            envd.proto and GENERATED protobuf/gRPC code — do not edit the .pb.go files
  events/              event bus, SSE, exec output buffers (v0.3)
  helper/              embedded sbx-exec binary and installer
  ids/                 prefixed random IDs
  mcp/                 MCP server                          (v0.3)
  metrics/             Prometheus collectors               (v0.2)
  netpolicy/           subnets, networks, egress proxy     (v0.2)
  orchestrator/        lifecycle, exec, files, pool, reaper, reconcile, snapshots
  sbxexec/             exec controller and file utilities shared by sbx-exec and envd (stdlib only)
  runtime/             Driver interface and shared types
    docker/            Docker Engine driver
    fake/              in-memory driver for tests
    firecracker/       Firecracker microVM driver (stretch; needs /dev/kvm)
    containerd/        containerd driver (stretch; needs a containerd socket)
  store/               SQLite, migrations, queries
    migrations/        goose SQL migrations
    queries/           sqlc SQL
    db/                GENERATED by sqlc — do not edit
  stream/              WebSocket exec protocol
  webui/               embedded dashboard, static serving  (v0.3)
    dist/              BUILT by Vite — do not edit or commit
pkg/client/            public Go client
api/openapi.yaml       API contract (source of truth for the API)
templates/             template Dockerfiles                (v0.2)
deploy/                config example, compose, systemd, grafana, helm
scripts/               install.sh and dev scripts
test/
  integration/         cross-package integration tests
  escape/              escape suite
examples/              fix-agent and fixtures              (v0.3)
sdk/                   python and typescript SDKs          (v0.3)
  typescript/src/schema.d.ts            GENERATED by openapi-typescript
  python/src/arcana/_generated/         GENERATED by openapi-python-client
web/                   React dashboard source              (v0.3)
  src/api/schema.d.ts  GENERATED by openapi-typescript
docs/                  docs site, spikes, decisions, tapes
specs/                 planned (ADR 0011): Quint and Bend models of the PRD §19 invariants
  quint/               ordering and concurrency models
  bend/                pure-decision models and conformance tests
```

Do not create new top-level directories without recording why in the Decision log.

## Go conventions

- Go version: latest stable, set in `go.mod`. `CGO_ENABLED=0` must always build.
- Format with `gofumpt`; imports grouped stdlib / third-party / internal.
- Pass `context.Context` as the first parameter of anything that does I/O or may block. Respect cancellation.
- Errors: wrap with `fmt.Errorf("doing x: %w", err)`; define sentinel or typed errors where callers branch on them; map to API errors only in `internal/api`.
- No package-level mutable state. Construct dependencies explicitly and pass them in (simple constructor injection; no DI framework).
- Define interfaces where they are consumed, keep them small. `runtime.Driver` is the deliberate exception (shared contract).
- Logging only through `*slog.Logger` passed in; include `sandbox_id`, `exec_id`, `request_id` attributes where known. Never log API keys, env values, file contents or command output.
- Time: inject a clock interface in code with timers or deadlines (reaper, watchdog, TTL) so tests do not sleep.
- Goroutines must have an owner and a shutdown path. Use `errgroup` for fan-out.
- Keep functions short and names plain. Comments explain *why*, not *what*. Exported identifiers have doc comments.

## Frontend conventions (`web/`, from v0.3)

- React + TypeScript (`strict: true`), built with Vite, packages managed by pnpm with a committed lockfile (`pnpm install --frozen-lockfile` in CI). Node LTS.
- Function components and hooks only. Keep components small; one page per route under `src/pages/`, shared pieces in `src/components/`.
- Server state lives in TanStack Query. No global state library. Live data from `EventSource` updates the query cache rather than parallel state.
- All API calls go through the generated typed client in `src/api/` (`openapi-fetch` + `schema.d.ts`). No hand-written fetch calls to `/v1`.
- Styling with Tailwind CSS. No `<style>` or `<script>` tags in markup, and nothing that requires loosening the CSP.
- Never store an API key or session token in `localStorage`, `sessionStorage` or JavaScript-readable cookies. Login posts the key once to `/v1/sessions`, and the browser only holds the `HttpOnly` cookie.
- Treat everything from a sandbox as hostile: exec output, file names, labels, env keys and template names render as text. ANSI colour codes are parsed into styled spans.
- Accessibility: semantic elements, labelled controls, visible focus, keyboard navigation, WCAG AA contrast; light and dark themes from `prefers-color-scheme`.
- ESLint (with the React hooks and jsx-a11y plugins) and Prettier must pass. Watch the bundle budget (PRD §8.2) when adding packages.

## Security rules (non-negotiable)

1. **Defaults stay safe.** Default runtime `runsc`, network mode `none`, the hardening flags in PRD FR-RL-2. Any code path that would start a sandbox without them is a bug.
2. **runc requires opt-in.** Never remove or bypass the `allow_insecure_runtime` guard.
3. **No shell string building.** Commands are argv arrays. The only shell invocation is `/bin/sh -c <user-provided shell string>` when the API caller explicitly used the `shell` field.
4. **Host never touches workspace files.** File operations and snapshot extraction happen inside the sandbox via exec. Do not read from Docker volume paths on the host, do not use `docker cp`, do not extract archives on the host.
5. **Validate every path** with the shared path validator against `allowed_roots` before use.
6. **Every resource access checks ownership.** Non-admin keys get `404` (not `403`) for resources they do not own, to avoid leaking existence.
7. **Every new endpoint** is in `api/openapi.yaml`, goes through auth middleware (except `/v1/health`), has size limits on request bodies, and has tests for unauthorized and wrong-owner access.
8. **Every limit has a cap.** No unbounded reads, buffers, retries, goroutines per request, or result sets. Use `io.LimitReader` and pagination.
9. **Secrets:** store only key hashes; compare in constant time; write key files with `0600`.
10. **No `open` network mode** and no TLS interception in the proxy.
11. **Escape tests are never weakened** to make them pass. If one fails, fix the implementation or mark the task blocked.
12. **Cookie sessions are narrow.** A session cookie reaches only the routes in `classifyRoute` (internal/auth), never exec, the exec stream, files or archives, and every write needs a matching `Origin` and the session's CSRF token; key management also needs the admin key re-entered (ADR 0008). Do not add a cookie-reachable route that runs code or moves files, accept a write without the token, or relax the Origin checks, without a new ADR and escape tests.
13. **No HTML from untrusted data.** No `dangerouslySetInnerHTML`, `innerHTML`, `eval` or `new Function` in `web/`, and the CSP in PRD FR-WD-9 is never loosened.

## Testing

- Unit tests next to code, table-driven, using the fake driver and an injected clock. No Docker in unit tests.
- Integration tests use build tag `integration`, create real containers, and **always clean up** (use `t.Cleanup` with destroy). They choose runsc if available and runc otherwise, logging which.
- **A cleanup removes only what its own run created.** Every Arcana on the host has the label `arcana.managed=true`, so remove by `arcana.instance=<installation ID>` or by a name that only this run uses. In a script, use `scripts/lib-cleanup.sh`. If the installation ID is unknown, remove nothing and print what is left. Never force a volume.
- **Before you report a cleanup, list the resources again** (containers, networks and volumes) and report what that list shows, not what you expect.
- Escape tests use build tag `escape` and must assert both that the attack failed and that Arcana and a second sandbox remain healthy.
- Use `-race` for all unit tests. Avoid `time.Sleep` in tests; poll with a deadline helper when waiting on real containers.
- Coverage target ≥ 70% for `internal/` excluding generated code.
- Test names describe behaviour: `TestExec_TimeoutKillsProcessGroup`.
- Dashboard: Vitest + React Testing Library for components and pages, with MSW mocking the API. Every view that shows sandbox data has a test proving HTML in that data renders as text. Playwright runs one end-to-end smoke test against a real Arcana in CI.

## Dependencies

Approved (prefer stdlib first):

| Need | Package |
|---|---|
| Docker | official Docker Engine Go client (`github.com/docker/docker/client`, or its successor module `github.com/moby/moby/client` if that is current — pick one and record it) |
| CLI | `github.com/spf13/cobra` |
| Config | `github.com/knadh/koanf/v2` |
| SQLite | `modernc.org/sqlite` (never `mattn/go-sqlite3`: it needs CGO) |
| Migrations | `github.com/pressly/goose/v3` |
| SQL codegen | `sqlc` (tool) |
| OpenAPI codegen | `github.com/oapi-codegen/oapi-codegen` (tool, std `net/http` server) |
| Generated OpenAPI runtime | `github.com/oapi-codegen/runtime` (Apache-2.0; owner approved) |
| WebSocket | `github.com/coder/websocket` |
| Metrics | `github.com/prometheus/client_golang` |
| MCP | official MCP Go SDK (`github.com/modelcontextprotocol/go-sdk`) |
| Concurrency | `golang.org/x/sync` |
| Integration test helpers | `github.com/testcontainers/testcontainers-go` (optional) |
| Firecracker (stretch) | `github.com/firecracker-microvm/firecracker-go-sdk` |
| Netlink (stretch) | `github.com/vishvananda/netlink` |
| envd RPC (stretch; owner approved 2026-11-15) | `google.golang.org/grpc`, `google.golang.org/protobuf`, `golang.org/x/sys` |
| containerd driver (stretch; owner approved 2026-11-15) | `github.com/containerd/containerd/v2` |
| Proto code generation (tools; owner approved 2026-11-15) | `github.com/bufbuild/protocompile` (via `scripts/genproto`), `protoc-gen-go`, `protoc-gen-go-grpc` |

Dashboard (`web/`, from v0.3):

| Need | Package |
|---|---|
| UI | `react`, `react-dom` |
| Routing | `react-router` |
| Server state | `@tanstack/react-query` |
| Large lists and logs | `@tanstack/react-virtual` |
| Styling | `tailwindcss` |
| API types and client | `openapi-typescript` (dev), `openapi-fetch` |
| Build | `vite`, `typescript` |
| Tests | `vitest`, `@testing-library/react`, `@testing-library/user-event`, `msw`, `@playwright/test` |
| Lint and format | `eslint` (with `eslint-plugin-react-hooks`, `eslint-plugin-jsx-a11y`), `prettier` |

No component libraries, CSS-in-JS runtimes or state libraries without a Decision log entry.

Go side: no web frameworks, ORMs, DI containers, assertion libraries beyond the stdlib (`testing`, `cmp` via `github.com/google/go-cmp` is allowed). Anything else needs a Decision log entry explaining why and its license (must be compatible with Apache-2.0). Tools go in `tools.go` or `go tool` directives so versions are pinned.

## Generated code

- Never hand-edit `internal/api/gen/`, `internal/store/db/`, `internal/envd/envdpb/*.pb.go`, `web/src/api/schema.d.ts`, `sdk/typescript/src/schema.d.ts` or `sdk/python/src/arcana/_generated/`.
- Never commit `internal/webui/dist/` contents (only its `.gitkeep`).
- Change `api/openapi.yaml` or SQL in `internal/store/queries/`, then `make generate` (and `make web-generate` from v0.3 when the API changed, and `make sdk-generate` when the SDKs are affected), and commit both source and generated output.
- Migrations are append-only once released: add a new migration rather than editing an old one.

## API changes

1. Edit `api/openapi.yaml` first.
2. Regenerate (`make generate`, plus `make web-generate` from v0.3).
3. Implement handler and tests.
4. Update `pkg/client`, CLI and (from v0.3) MCP tools, SDKs (`make sdk-generate`, then the hand-written wrappers) and dashboard pages if affected.
5. Update PRD §10 if the design changed.

Breaking changes to `/v1` after v0.1 require a Decision log entry.

## Commits and changelog

- Conventional Commits: `feat:`, `fix:`, `refactor:`, `test:`, `docs:`, `build:`, `ci:`, `chore:`, with an optional scope (`feat(exec): stream stdin`).
- Reference the phase ID in the body when relevant (`Phase: P5`).
- User-visible changes get a line under `## [Unreleased]` in `CHANGELOG.md`.

## Environment notes

- Linux with Docker ≥ 24 and cgroups v2 is required for integration and escape tests.
- Install gVisor for meaningful security tests: add gVisor's apt repository, install `runsc`, then `sudo runsc install` and restart Docker. `arcana doctor` reports whether it worked.
- On WSL2, Docker and runsc usually work; Firecracker is optional. On macOS use a Linux VM.
- Dashboard work needs Node LTS and pnpm (`corepack enable`). Nothing else in the repo does, and running Arcana never needs Node.
- Tests that need runsc or `/dev/kvm` must skip with a clear message when unavailable, never fail silently or pass vacuously.
- The LLM used by `examples/fix-agent` is configured through env vars (`FIXAGENT_BASE_URL`, `FIXAGENT_MODEL`, `FIXAGENT_API_KEY`); the default targets a local Ollama endpoint. Never commit API keys.

## Definition of done (baseline for every phase)

- [ ] Phase Definition of Done commands in `docs/PLAN.md` (or `docs/phases/`) pass.
- [ ] `make check` passes; integration, escape, `make web-check`, and SDK/Helm checks pass when relevant.
- [ ] Tests cover success, failure and limit cases.
- [ ] No security rule violated; no default weakened.
- [ ] Docs, `docs/PRD.md`, `CHANGELOG.md` and `docs/DECISIONS.md` updated where relevant.
- [ ] `docs/PLAN.md` status and `Handoff notes` updated; small Conventional Commits made cleanly.
