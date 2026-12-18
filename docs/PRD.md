# PRD — Arcana

> **Arcana** runs coding agents in a sandbox, under your rules, and only lets verified changes out. It is a self-hosted, open-source sandbox orchestrator with a policy file and a verification gate, shipped as one Go binary.

| Field | Value |
|---|---|
| Status | Draft 1.1 (verification-first direction, [ADR 0011](decisions/0011-verification-first.md)) |
| Owner | @brendatamaar |
| Last updated | 2026-12-15 |
| License | Apache-2.0 |
| Go module | `github.com/brendatamaar/arcana` |
| Companion docs | `PLAN.md` (execution order and status), `AGENTS.md` (how to work in this repo) |

---

## 1. Summary

AI agents increasingly need to *execute* code, not just write it: running tests, installing packages, reproducing bugs, analysing data. Running that code directly on a host is dangerous, because the code is produced by a model that can be wrong or manipulated through prompt injection.

Arcana is a single Go binary that turns any Linux machine with Docker into a sandbox service. Agents call a REST/WebSocket API (or MCP tools) to create isolated sandboxes, run commands with streamed output, move files in and out, snapshot state, and fork sandboxes to try several solutions in parallel. Isolation defaults to **gVisor**, with strict resource limits, no network access by default, and an optional egress allowlist.

The project is distributed for **self-hosting**: users install and operate it themselves. There is no hosted service.

From Draft 1.1 the project has three layers (ADR 0011), and new work follows this order:

1. **Sandbox** (exists today): isolated, resource-limited, network-restricted execution.
2. **Guardrails**: one policy file, read from the base commit, that states the allowed hosts, protected paths, time and turn limits, required checks and approvals.
3. **Verification**: a gate that checks an agent's patch in a fresh sandbox and returns a verdict: `pass`, `fail` or `needs-human`. The gate is the main selling point. It also works alone, locally and in CI, on a patch from any agent or human, without Arcana running the agent. A change leaves the sandbox only after a `pass`, or after a `needs-human` that a human approved.

Everything built before this direction stays and keeps working. Work on containerd, Firecracker, Helm, the dashboard, the SDKs, the warm pool and snapshots is frozen: bug and security fixes only (§3.2).

## 2. Problem

- Agent builders need a safe place to execute model-generated code. Plain Docker shares the host kernel and is not a reliable security boundary for hostile code.
- Hosted sandbox products exist, but some teams cannot or will not send code to a third party (compliance, cost, data residency, offline environments).
- Building isolation correctly is hard: process cleanup, resource limits, network egress control, path-traversal-safe file transfer, leaked containers after crashes, and fast startup. Each team re-solves these badly.
- A coding agent that runs in a sandbox still produces a patch that someone has to trust. Teams either review every line by hand or merge on the agent's own claim that tests pass. An agent can delete or weaken tests, edit CI files, or report a success it did not earn, and existing CI proves little when the patch itself can change the checks.
- The rules for an agent (which hosts it may reach, which files it must not touch, how long it may run) live in prompts and habits, not in one file that tooling enforces and the agent cannot change.

## 3. Goals and non-goals

### 3.1 Goals

1. **Safe by default.** Untrusted code cannot reach the host, other sandboxes, the host network, or cloud metadata endpoints with the default configuration.
2. **Agent-friendly API.** A small, predictable API for lifecycle, exec, files, snapshots and forks, plus an MCP server so MCP-capable agents can use it with no glue code.
3. **Easy to self-host.** One static binary, one config file, a `doctor` command that diagnoses the host, and install paths for curl, Docker Compose and systemd.
4. **Fast enough for agent loops.** A warm pool makes sandbox acquisition feel instant; exec overhead is low.
5. **Observable and auditable.** Prometheus metrics, structured logs, and an audit trail of every command, file write and egress decision.
6. **Pluggable runtimes.** A driver interface so Docker+gVisor, Docker+runc and (later) Firecracker can be swapped and benchmarked.
7. **Zero cost to develop and run.** Only open-source dependencies; CI on free GitHub Actions; no paid services required.
8. **Rules in one file.** A single policy file states what an agent may reach, touch and spend, and what must pass before a change leaves the sandbox. The policy comes from the base commit, never from the patch.
9. **Only verified changes get out.** A gate judges a patch in a fresh sandbox and reports `pass`, `fail` or `needs-human`. Missing evidence never counts as a pass (INV-9, INV-10, INV-15).
10. **The gate stands alone.** It runs locally and in CI on a patch from any agent or human, with no running Arcana server and no Arcana-run agent.
11. **Agent-neutral runs.** Arcana runs an agent through an adapter interface and refuses to start a run whose policy it cannot enforce (INV-14).

### 3.2 Non-goals

- A hosted or multi-region service.
- Multi-node clustering or scheduling (single node only through v0.3).
- Native Windows or macOS runtimes (they are supported only through a Linux VM or WSL2).
- GPU workloads.
- Long-lived development environments (sandboxes are ephemeral; maximum TTL is capped).
- Implementing a coding agent. Arcana runs and constrains other agents' official CLIs; it ships no model loop of its own. The reference agent in `examples/fix-agent` stays a demo.
- A hosted service of any kind, including a hosted gate.
- Agents that are not coding agents.
- Quint or Bend support for users' repositories. Quint and Bend are used only for Arcana's own specifications (§19).
- Stopping a deliberately malicious patch with certainty. Patch code runs alongside the tests, so the gate reduces that risk and does not remove it (INV-15, §12.5).
- New work in **frozen areas**: the containerd and Firecracker drivers, the Helm chart, the dashboard, the Python and TypeScript SDKs, the warm pool, and snapshots and forks. They keep working and keep their requirements. Only bug and security fixes are accepted. Regenerating generated code after an API change is not new work.
- Defending against hardware side channels or kernel 0-days beyond what gVisor provides.

## 4. Users

| Persona | Description | Needs |
|---|---|---|
| **Agent builder** (primary) | Developer building a coding or data agent | Simple SDK/MCP, fast exec, streaming output, parallel attempts |
| **Self-hoster / platform engineer** | Runs Arcana for a team on a VM or bare metal | Easy install, safe defaults, metrics, clear docs, upgrades |
| **Security reviewer** | Evaluates whether Arcana is safe to deploy | Threat model, escape test suite, audit log, honest limitations |
| **Portfolio reviewer** | Recruiter or engineer skimming the repo | README recording, live dashboard demo, benchmarks, architecture write-up |
| **Repo owner** (verification) | Maintainer who lets agents propose changes to a Go or TypeScript repo | One policy file, a verdict they can trust, a clear reason for every `fail` and `needs-human`, control over what is published |
| **CI maintainer** | Wires the gate into a pipeline | A command that needs only Docker and runsc, machine-readable verdicts, stable exit codes, no server to operate |

## 5. User stories

- **US-1** As an agent builder, I create a Python sandbox and run `pytest` with live output in under a second when the warm pool has capacity.
- **US-2** As an agent builder, I upload a repository archive, run commands, read changed files, and download results.
- **US-3** As an agent builder, I snapshot a sandbox after installing dependencies and fork five copies to try five fixes in parallel.
- **US-4** As an agent builder, I connect Claude (or any MCP client) to Arcana and it can run code with no custom integration code.
- **US-5** As a self-hoster, I run one install command, then `arcana doctor` tells me exactly what is missing on my host and how to fix it.
- **US-6** As a self-hoster, I allow sandboxes to reach `pypi.org` but nothing else, and I can see every outbound request in the audit log.
- **US-7** As a self-hoster, I am confident that a crash or restart of Arcana never leaves orphaned containers running.
- **US-8** As a security reviewer, I run the escape test suite on my own host and see every attack contained.
- **US-9** As a self-hoster, I see active sandboxes, exec latency and pool status in Grafana.
- **US-10** As an agent builder or self-hoster, I open `/ui` in a browser and watch sandboxes and their commands live while an agent works, with nothing extra to install.
- **US-11** As a repo owner, I write one policy file in my repository, and every run and every gate check uses the version from the base commit, whatever the agent changed.
- **US-12** As a CI maintainer, I run `arcana gate` on a pull request from any author, with no Arcana server, and get a verdict, a reason and an exit code.
- **US-13** As a repo owner, I see `needs-human` when a patch edits tests, build config, CI files or lockfiles, and I can read exactly why.
- **US-14** As a repo owner, I start a Claude Code run on a task, it works in a sandbox limited to the hosts I allowed, and I get back a patch that was already verified.
- **US-15** As a repo owner, I approve a `needs-human` patch with a credential different from the one that started the run, and a late or replayed approval does nothing.
- **US-16** As a repo owner, I publish a verified patch to a new branch without the agent ever holding push credentials, and I can retry a failed push without verifying again.

## 6. Release scope

| Release | Theme | Contents |
|---|---|---|
| **v0.1** | Core MVP | Config, SQLite store, API keys, Docker driver (runsc/runc), sandbox lifecycle, sync and streaming exec, files API, resource limits, workspace backends, TTL/idle reaper, startup reconciliation, CLI, `doctor`, Go client, escape suite v1 |
| **v0.2** | Self-hosting ready | Official templates, template registry, warm pool, network allowlist with egress proxy, audit log, metrics and Grafana dashboard, quotas and rate limits, escape suite v2 (network), GoReleaser, install script, Compose, systemd, docs |
| **v0.3** | Agent ecosystem and showcase | Snapshots, restore and fork, MCP server, Python and TypeScript SDKs, reference fix agent, benchmark harness, minimal read-only React web dashboard, docs site, terminal recordings, devcontainer |
| **v0.4** | Existing stretch work, released as is | In-sandbox daemon (`envd`), Firecracker driver, runtime comparison benchmarks, full web dashboard (write actions, key management, audit view), containerd driver, Helm chart. Firecracker and containerd are marked **experimental**. Frozen: bug and security fixes only |
| **v0.5** | Standalone gate | `arcana gate` with no server; the policy parts it needs (FR-PL-1, FR-PL-3, FR-PL-5, FR-PL-6, FR-PL-8 and the gate part of FR-PL-7); Gates 1 to 3; the dependency install step; verdicts and evidence (INV-9, INV-10, INV-11, INV-15); and the sandbox fixes for INV-2, INV-3 and INV-4. `needs-human` is only reported: there is no approval and no publishing |
| **v0.6** | Agent runs | Run lifecycle, agent adapter interface, Claude Code adapter, approvals and the approve permission, publishing, enforcement preflight (INV-8, INV-12, INV-13, INV-14) |
| **v0.7** | Second agent | Codex adapter, designed together with the interface in v0.6. Other agents are later candidates, each needing a terms review first |

Requirement tags below (`[v0.1]`, `[v0.2]`, …) state the release in which each requirement must be met. A requirement in a frozen area is met by the existing implementation. Phases for v0.5 onward are planned after this PRD is approved; `docs/PLAN.md` is updated then, not here.

## 7. Functional requirements

### 7.1 Sandbox lifecycle (LC)

- **FR-LC-1 [v0.1]** Create a sandbox from a template with optional overrides: TTL, idle timeout, resources (CPUs, memory, disk, PIDs), environment variables, labels, network policy.
- **FR-LC-2 [v0.1]** Get, list (filter by state and label) and destroy sandboxes. A key sees only its own sandboxes unless it is an admin key.
- **FR-LC-3 [v0.1]** Sandbox states: `creating → running → destroying → destroyed`, plus terminal states `failed` and `expired`. Every transition is persisted with a timestamp and, where relevant, a reason.
- **FR-LC-4 [v0.1]** TTL: each sandbox has an absolute `expires_at`. Requested TTL is capped by `limits.max_ttl_seconds`.
- **FR-LC-5 [v0.1]** Idle timeout: a sandbox with no API activity (exec, files, keepalive) for `idle_timeout_seconds` is destroyed. A user command or file transfer (snapshot transfers included) counts as activity for as long as it runs, and the idle clock restarts when it ends. It starts when the sandbox becomes `running`, and restoring a snapshot counts as a transfer from that moment. The workspace watchdog scan is not activity. The absolute TTL and the exec time limits still apply to running work, so it can never keep a sandbox past its TTL.
- **FR-LC-6 [v0.1]** Keepalive endpoint extends idle time (never beyond `expires_at`).
- **FR-LC-7 [v0.1]** Reaper destroys expired and idle sandboxes; reason recorded (`ttl`, `idle`, `exec_deadline`, `disk_quota`, and `disk_check_failed` when the disk checks of a sandbox keep failing, see INV-5).
- **FR-LC-8 [v0.1]** Startup reconciliation: on start, Arcana lists all containers, networks and volumes carrying the label `arcana.managed=true`, compares them with the database, destroys orphans, and marks database records whose containers are gone as `failed` with reason `lost`.
Startup reconciliation finishes before the API listener opens and is scoped to the persistent installation ID. Healthy running sandboxes are preserved; interrupted creates, missing/stopped containers and sandboxes with unfinished exec records fail closed with reason `lost` (an unfinished disk check is only closed, INV-5). Startup waits at most 20 seconds for their cleanup; destroys that take longer continue in the background. Other leftovers are removed within 20 more seconds; what cannot be removed is logged, and the running sweep tries again (INV-4, Docker; for containerd it stops startup). While `arcana doctor` is running, startup leaves containers without a record to the sweep (Docker). Pending destruction is resumed. The egress proxies of preserved Docker sandboxes are restarted before any record changes: a missing proxy image, a failure of every proxy or a Docker that stops answering meanwhile stops startup and ends no sandbox, while a proxy that fails twice on its own, with Docker answering, ends only its sandbox. Only one server can use a data directory at a time. Interrupted execs receive an end timestamp and cancellation flag, with unknown exit codes left NULL. Reaper and volume watchdog use independent context-owned loops that are joined before closing the runtime or database. Watchdog scans run sequentially through supervised argv-only `du -sb /workspace`, with a time limit per sandbox of 10, 30 or 60 seconds for the whole check, repeated scans included (INV-5), 4096-byte combined output cap, normal exec admission and cleanup proof, and no idle activity updates. Absolute TTL takes precedence over idle expiration.

- **FR-LC-9 [v0.1]** Global and per-key concurrency limits (`max_sandboxes`, `max_sandboxes_per_key`); creation beyond the limit fails with `quota_exceeded`. A create that was given up at its deadline (INV-4) still counts until the runtime has stopped it.
- **FR-LC-10 [v0.2]** Warm pool: per template (and network mode), keep N pre-started sandboxes. Acquisition from the pool must apply the requested env, labels and limits that can be changed after start; requests needing incompatible settings fall back to a cold start.

### 7.2 Command execution (EX)

- **FR-EX-1 [v0.1]** Sync exec: run a command and return `exit_code`, `stdout`, `stderr`, `duration_ms`, `timed_out`, `truncated`.
- **FR-EX-2 [v0.1]** Commands are given either as an argv array (`cmd`) or as a shell string (`shell`, executed with `/bin/sh -c`). Exactly one must be set. Arcana never builds shell strings by concatenation.
- **FR-EX-3 [v0.1]** Options: `cwd` (default `/workspace`), `env`, `timeout_seconds` (default and max from config), optional `stdin` (base64) for sync exec.
- **FR-EX-4 [v0.1]** Timeout and cancellation terminate the **entire process tree** of the command, not just the top process.
- **FR-EX-5 [v0.1]** Output capture is capped per exec (`limits.exec.max_output_bytes`, combined stdout+stderr). Beyond the cap, output is discarded, the command keeps running until it exits or times out, and the result has `truncated: true`.
- **FR-EX-6 [v0.1]** Host-side hard deadline: if an exec has not ended `timeout + 10s` after start, Arcana destroys the sandbox with reason `exec_deadline`.
- **FR-EX-7 [v0.1]** Streaming exec over WebSocket (§10.4): live stdout/stderr, stdin, stdin close, cancel, optional TTY with resize.
- **FR-EX-8 [v0.1]** Every exec is recorded (`execs` table): argv or shell string, timing, exit code, timed_out, truncated, output byte counts. Output content is not stored.
- **FR-EX-9 [v0.1]** Concurrent execs in one sandbox are allowed, capped by `limits.exec.max_concurrent_per_sandbox`.

### 7.3 Files (FS)

- **FR-FS-1 [v0.1]** Write a file (raw body), read a file (raw response), list a directory (optionally recursive with a depth limit), delete a path.
- **FR-FS-2 [v0.1]** Upload a `.tar.gz` archive and extract it into a directory; download a directory as `.tar.gz`.
- **FR-FS-3 [v0.1]** Paths must be absolute, are lexically cleaned, and must be under an allowed root (`/workspace`, `/tmp` by default). `..` escapes are rejected with `invalid_path`.
- **FR-FS-4 [v0.1]** All file operations execute **inside** the sandbox (via exec of tools in the sandbox), never by the host opening files from the workspace on the host filesystem. This makes symlink tricks harmless: they can only resolve to paths inside the sandbox.
- **FR-FS-5 [v0.1]** Size caps: `limits.files.max_file_bytes` per file, `limits.files.max_archive_bytes` per archive.
File transfers use the supervised exec path, including ownership, concurrency, activity, cleanup proof and host deadlines. The argv-only helper validates the same allowed roots (1..16) as the host. Writes use a bounded temporary file and atomic rename; oversized and interrupted writes preserve the previous file (section 9.4). Reads stat the opened regular-file descriptor before sending a bounded size header and exactly that many bytes. Directory listings are limited to depth 1..100, 1000 entries and 8 MiB of metadata. Archive extraction remains entirely inside the sandbox; compressed streams are capped, and a failed extraction may leave partial sandbox files. A failure after binary HTTP headers aborts the response rather than appending a JSON error.

- **FR-FS-6 [v0.1]** File writes and deletes are recorded in the audit log (path and size, not contents) from v0.2.

### 7.4 Resource limits and workspace (RL)

- **FR-RL-1 [v0.1]** Enforce per sandbox: CPU quota, memory (swap disabled: memory-swap equals memory), PID limit, open-file limit.
- **FR-RL-2 [v0.1]** Hardening flags on every sandbox container: drop all capabilities, `no-new-privileges`, read-only root filesystem, non-root user (UID 1000), tmpfs `/tmp` and `/run/sbx`, no Docker socket or host paths mounted (except the read-only helper binary, §9.4).
- **FR-RL-3 [v0.1]** Workspace backends (`workspace.backend`):
  - `volume` (default): a Docker named volume per sandbox mounted at `/workspace`. Disk use is checked by a watchdog every `workspace.check_interval_seconds`; exceeding `disk_mb` destroys the sandbox with reason `disk_quota`, and checks that keep failing destroy it with reason `disk_check_failed` (INV-5). This is a soft limit and is documented as such.
  - `tmpfs`: a size-capped, executable tmpfs at `/workspace` with `nosuid,nodev` (sandbox builds must run from their workspace). This is a hard limit, but it is memory-backed, so its size counts against host RAM.
- **FR-RL-4 [v0.1]** Templates configure package managers to install into `/workspace` (for example a Python virtualenv at `/workspace/.venv`, `GOPATH=/workspace/.go`), because the root filesystem is read-only.

### 7.5 Network (NW)

- **FR-NW-1 [v0.1]** Mode `none` (default): the sandbox has no network interfaces besides loopback.
- **FR-NW-2 [v0.2]** Mode `allowlist`: the sandbox is attached to its own internal Docker network (no route out). An egress proxy (Arcana running in `proxy` mode in a dedicated container) is attached to that network and to an outbound network. Sandboxes receive `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY` variables. Direct connections fail because there is no route. For a runsc proxy, attach its complete network set before starting it; recreate it when that set changes. The proxy uses explicit operator-configured DNS upstreams on its outbound network rather than relying on Docker embedded DNS (validated in T0.5). T2.4 uses one dedicated proxy per sandbox, with a private container-local Unix control socket reached through a bounded trusted exec helper. Recreated proxies retain their internal IP/MAC to preserve neighbour caches.
- **FR-NW-3 [v0.2]** The proxy allows only hostnames on the sandbox's allowlist. HTTPS is handled through `CONNECT` without TLS interception; plain HTTP by `Host` header.
- **FR-NW-4 [v0.2]** SSRF protection: after DNS resolution the proxy rejects private, loopback, link-local (including `169.254.169.254`), multicast and unique-local addresses, and connects to the already-resolved IP to prevent DNS rebinding.
- **FR-NW-5 [v0.2]** Per-sandbox networks get subnets from Arcana's own pool (`network.subnet_pool`, `network.subnet_prefix`) to avoid exhausting Docker's default address pools.
- **FR-NW-6 [v0.2]** Allowlist presets per ecosystem (python, node, go) defined in config; requests can combine presets and explicit hostnames, capped by `network.max_allow_entries`.
- **FR-NW-7 [v0.2]** Every proxy decision (allow or deny, host, port, bytes, sandbox ID) is written to the audit log. Owner-approved sequencing: T2.4 emits bounded decision events with overflow counts; T2.5 connects them to SQLite audit storage. Both queues count overflow; storage errors are counted without blocking requests.
- **FR-NW-8** Mode `open` (unrestricted egress) is **not supported** in any release. This is deliberate.

### 7.6 Templates (TP)

- **FR-TP-1 [v0.1]** A template maps a name to an image plus defaults (resources, TTL, env, workdir, network preset, warm pool size). v0.1 ships a minimal `base` template defined in the default config and built locally from `templates/base/Dockerfile`.
- **FR-TP-2 [v0.2]** Official templates `base`, `python`, `node`, `go`, built from Dockerfiles in `templates/` and published to `ghcr.io/brendatamaar/arcana-<name>` by CI on release tags.
- **FR-TP-3 [v0.2]** `GET /v1/templates` lists configured templates and their defaults.
- **FR-TP-4 [v0.2]** Users can add their own templates in config; images must have `/bin/sh`, `tar`, `du`, `/bin/sleep` supporting `infinity`, and support UID 1000 (a named user is optional). For volume workspaces, `/workspace` must exist in the image and be owned by UID/GID 1000 so Docker copy-up provisions a writable volume without privileged sandbox execution. Images declaring additional writable volumes outside `/workspace`, `/tmp` and `/run/sbx` are rejected.

### 7.7 Snapshots and fork (SN)

- **FR-SN-1 [v0.3]** Create a snapshot of a running sandbox: a compressed tar of `/workspace` streamed out through exec, stored opaquely under `data_dir/snapshots/`, plus metadata (template, env, resources, network policy, source sandbox).
- **FR-SN-2 [v0.3]** Snapshots capture the **workspace only**, not running processes or changes outside `/workspace`. This is documented clearly.
- **FR-SN-3 [v0.3]** Create a sandbox `from_snapshot`: create from the snapshot's template, then stream the archive into `/workspace` and extract it inside the sandbox. The host never extracts snapshot archives.
- **FR-SN-4 [v0.3]** Fork: create N sandboxes (capped by `snapshots.max_fork`) from one snapshot in one request, in parallel, with optional overrides.
- **FR-SN-5 [v0.3]** List, get and delete snapshots; per-key count limit and global storage limit.
Snapshots are owned by the key that created them; other non-admin keys receive `snapshot_not_found`. An archive is capped by the smaller of `limits.files.max_archive_bytes` and the remaining `snapshots.max_total_bytes` budget, and the count and byte budget of in-flight snapshots is reserved before streaming, so concurrent requests cannot overshoot. The host writes the opaque archive to a private temporary file, renames it into `data_dir/snapshots/<id>.tar.gz` (mode `0600`, directory `0700`) and records its size and SHA-256. Environment *values* are never stored, so only env keys are recorded and a restored sandbox starts without them. A restore re-hashes the archive on the descriptor it then streams and refuses a mismatch, then extracts inside the sandbox with `tar -xzf - --no-same-owner --no-same-permissions -C /workspace`. A failed restore destroys the new sandbox (reason `restore_failed`) rather than returning a partly populated one. Restores always cold-start (never from the warm pool) and report source `snapshot`. Startup reconciliation removes interrupted `.part` files and archives without a record. A workspace that changes while it is archived can make the snapshot fail (tar exits non-zero); callers should quiesce writers first.

### 7.8 Authentication and authorization (AU)

- **FR-AU-1 [v0.1]** All `/v1` endpoints except `/v1/health` require `Authorization: Bearer <api_key>`. From v0.3, safe methods may instead use a dashboard session cookie (FR-WD-4, FR-WD-5).
- **FR-AU-2 [v0.1]** API keys have the form `arc_live_<32 random base62 chars>`. Only the SHA-256 hash and an 8-character display prefix are stored.
- **FR-AU-3 [v0.1]** On first start with an empty database, Arcana creates an admin key, prints it once to the terminal, and writes it to `data_dir/admin.key` with mode `0600`.
- **FR-AU-4 [v0.1]** Admin keys can create, list and revoke keys and see all sandboxes. Non-admin keys see and operate only on resources they created.
- **FR-AU-5 [v0.1]** CLI `arcana keys create|list|revoke` works directly against the local database (for operators on the host).
- **FR-AU-6 [v0.2]** Per-key token-bucket rate limit on sandbox creation (`limits.create_per_minute_per_key`, default 30, range 1..10000). Authenticated creation attempts consume tokens before JSON decoding and quota reservation (after the outer request-size cap); other operations do not. The bucket refills continuously, with capacity equal to the per-minute rate. Denials return `rate_limited` and integer-seconds `Retry-After`. Bucket state is capped at 10000 keys; idle entries can be reclaimed after two minutes. At capacity, new keys fail closed with a bounded retry delay. State resets on daemon restart.

### 7.9 CLI (CL)

- **FR-CL-1 [v0.1]** Subcommands: `serve`, `doctor`, `keys`, `sandbox create|list|get|rm`, `exec`, `files put|get|ls`, `version`. Client subcommands use `--server` and `--api-key` (or `ARCANA_URL`, `ARCANA_API_KEY`).
- **FR-CL-2 [v0.1]** `arcana exec <id> -- <argv...>` streams output and exits with the remote command's exit code.
Client commands accept `--server`/`--api-key` (or `ARCANA_URL`/`ARCANA_API_KEY`), and `--json` for metadata. Exec requires `<id> -- <argv...>`; normal mode streams stdout/stderr, while JSON mode drains both and emits terminal metadata. `--stdin` forwards input; `--tty` implies stdin and requires a Linux terminal, with raw mode restored on completion and initial terminal dimensions forwarded. Files use `put <id> <local-file|-> <sandbox-path>`, `get <id> <sandbox-path> [local-file|-]`, and `ls <id> <sandbox-path>`. Downloads are raw bytes and reject `--json`; a named local destination is created with mode 0600 and must not already exist.

- **FR-CL-3 [v0.2]** `arcana proxy` runs the egress proxy (used inside the proxy container).
- **FR-CL-4 [v0.3]** `arcana mcp` runs the MCP server over stdio.
- **FR-CL-5 [v0.3]** `arcana bench` runs the benchmark scenarios and writes JSON and Markdown results.
- **FR-CL-6 [v0.5]** `arcana gate` runs the verification gate (FR-GT-1) without a server. Run, approve and publish subcommands arrive in v0.6 with §7.15.

### 7.10 Doctor (DR)

- **FR-DR-1 [v0.1]** `arcana doctor` checks and reports, each as pass, warn or fail with a fix hint:
  - OS is Linux; kernel version; cgroups v2 mounted
  - Docker reachable; Docker version; storage driver
  - `runsc` registered as a Docker runtime and able to run a test container
  - `/dev/kvm` present (informational, for future Firecracker support)
  - data directory exists and is writable; database opens; migrations current
  - configured template images present or pullable
  - (v0.2) subnet pool does not overlap existing host routes or Docker networks
- **FR-DR-2 [v0.1]** Exit code is non-zero if any check that blocks `serve` fails. `--json` prints machine-readable output.
- **FR-DR-3 [v0.1]** `serve` refuses to start if the configured OCI runtime is `runc` unless `runtime.docker.allow_insecure_runtime: true`, and logs a prominent warning when it is.

Doctor runs independent checks with a 90-second diagnostic budget and a 30-second per-probe deadline; runtime probe cleanup has a separate 10-second bound. It creates the data directory if needed, verifies private temporary-file writes, and opens/applies embedded database migrations. Template checks inspect local images without pulling; missing images warn, but runtime proof requires at least one installed configured template. Runtime probes create a hardened, network-none tmpfs sandbox under the installation ID, verify sbx-exec cleanup, and remove the probe on success or failure. With explicit runc opt-in, runsc availability is advisory and runc proof remains mandatory; kernel >= 5.3 blocks runc startup, while runsc helper proof determines compatibility for runsc. KVM is informational. Serve performs these checks after reconciliation and before listener admission.

### 7.11 Audit (AD)

- **FR-AD-1 [v0.2]** Audit events: key created or revoked, sandbox created or destroyed (with reason), exec started (argv or shell string, cwd), file written or deleted (path, size), archive uploaded, snapshot created, egress decision.
- **FR-AD-2 [v0.2]** Stored in SQLite, queryable by admin keys via `GET /v1/audit` (filter by sandbox, key, action, time range), pruned after `audit.retention_days`. The writer has a 256-event queue, 128 KiB metadata cap and counted overflow/storage failures. Pruning runs at startup and daily. API-key-shaped credentials are redacted even in explicit command metadata. Pagination uses timestamp/ID cursors. File deletion records the sandbox-local entry size observed before removal (symlinks are not followed; directory sizes are not recursive totals).

### 7.12 MCP server (MC)

- **FR-MC-1 [v0.3]** Built on the official MCP Go SDK; stdio transport; acts as a client of a running Arcana API (`--server`, `--api-key`).
- **FR-MC-2 [v0.3]** Tools: `create_sandbox`, `run_command`, `read_file`, `write_file`, `list_files`, `snapshot_sandbox`, `fork_sandbox`, `destroy_sandbox`. Tool descriptions state limits clearly (timeouts, output caps, workspace-only snapshots).
- **FR-MC-3 [v0.3]** Sandboxes created by an MCP session are labelled `mcp_session=<id>` and destroyed when the session ends, unless the tool call asked to keep them.

### 7.13 SDKs and reference agent (SD)

- **FR-SD-1 [v0.1]** Go client in `pkg/client` (public, documented, used by the CLI).
The v0.1 Go client accepts an injected HTTP client and contexts, exposes typed API errors, and does not automatically retry mutations or follow redirects. JSON responses default to a 64 MiB cap and binary transfers to 512 MiB (configurable from 1 byte to 1 GiB). Download bodies must be closed. Streaming exec returns bounded stdout/stderr readers, stdin/control methods and a terminal result; callers drain both readers concurrently and retain the context through Wait, or use Close to cancel and join. The client rejects incomplete terminal frames and disconnects without a terminal result.

- **FR-SD-2 [v0.3]** Python and TypeScript clients generated from `api/openapi.yaml`, with a small hand-written streaming exec wrapper.
- **FR-SD-3 [v0.3]** Reference agent `examples/fix-agent`: given a repository with a failing test, it creates a sandbox, explores and fixes the code using an LLM through any OpenAI-compatible endpoint (Ollama by default), and verifies the fix by running tests. `--parallel N` mode snapshots after setup and forks N attempts, keeping the first passing one.
- **FR-SD-4 [v0.3]** A fixtures set of 10 small buggy projects (Python, Node, Go) with hidden tests for evaluating the agent.

### 7.14 Web dashboard (WD)

- **FR-WD-1 [v0.3]** A web dashboard built with React and TypeScript, compiled to static files, embedded in the binary and served at `/ui` on the API listener. It can be disabled with `ui.enabled: false`.
- **FR-WD-2 [v0.3]** Pages:
  - **Login:** paste an API key; it is exchanged for a browser session (FR-WD-4) and never stored by the browser.
  - **Overview:** version, runtime, active sandboxes by template, warm pool fill per template, recent terminations with reasons.
  - **Sandboxes:** list filterable by state, template and label, updated live.
  - **Sandbox detail:** spec, state history, TTL and idle countdowns, exec history, and a live log viewer that tails the output of running execs.
  - **From T4.4:** create a sandbox from a template, keep alive, snapshot and destroy from the detail page, a **Snapshots** page (list, fork, delete), and admin-only **Keys** (create, revoke, with the admin key re-entered) and **Audit** pages.
- **FR-WD-3 [v0.3, extended in T4.4]** v0.3 shipped the dashboard read-only. From T4.4 it also creates, destroys and keeps alive sandboxes, creates, forks and deletes snapshots, manages API keys (admin sessions) and shows the audit log (admin sessions). It never runs commands or transfers files: those need an API key. Every write is protected as in FR-WD-5 (ADR 0008).
- **FR-WD-4 [v0.3]** Browser sessions: `POST /v1/sessions` (authenticated with an API key) creates a session and sets its token as a cookie with `HttpOnly`, `SameSite=Strict`, `Path=/`, and `Secure` unless the request is plain HTTP to a loopback address. Only the SHA-256 hash of the token is stored. Sessions expire after `ui.session_ttl_seconds` and stop working as soon as the underlying key is revoked. `DELETE /v1/sessions/current` logs out.
- **FR-WD-5 [v0.3, changed in T4.4]** Session cookies reach only the dashboard's own routes (an allowlist, `classifyRoute` in `internal/auth`): its read endpoints (`GET`/`HEAD`), `POST /v1/sandboxes`, `DELETE /v1/sandboxes/{id}`, `POST /v1/sandboxes/{id}/keepalive`, `POST /v1/sandboxes/{id}/snapshots`, `POST /v1/snapshots/{id}/fork`, `DELETE /v1/snapshots/{id}`, key management (`POST /v1/keys`, `DELETE /v1/keys/{id}`) and `DELETE /v1/sessions/current`. Every other request authenticated only by a cookie, including exec, the exec stream, files and archives, is rejected with `403 forbidden`. Cookie-authenticated requests must carry an `Origin` matching the server's own origin or `ui.allowed_origins` (reads may use `Sec-Fetch-Site: same-origin` instead). Writes also need the session's CSRF token in `X-CSRF-Token`, and key management also needs the admin API key re-entered in `X-Arcana-Reauth`, matching the session's own admin key. The token is `HMAC-SHA256(session token hash, "arcana-csrf-v1")`, returned by `POST /v1/sessions` and `GET /v1/sessions/current`. v0.3 allowed every `GET` with a same-origin cookie, which reached the exec stream and file reads; the allowlist closes that. See ADR 0008.
- **FR-WD-6 [v0.3]** Event stream `GET /v1/events` (Server-Sent Events): sandbox created, state changed and destroyed (with reason), exec started and ended (metadata only), and pool level changes, filtered to what the caller may see. Events carry increasing IDs; the server keeps the last `ui.event_buffer` events so a reconnecting client resumes with `Last-Event-ID`. A client too slow to keep up is sent a `reset` event and disconnected, and must refetch state.
- **FR-WD-7 [v0.3]** Exec output tail `GET /v1/sandboxes/{id}/execs/{exec_id}/output` (SSE): replays buffered output, then streams live output until the exec ends. Both sync and streaming execs feed a per-exec in-memory ring buffer (`limits.exec.tail_buffer_bytes`) that is dropped `limits.exec.tail_retention_seconds` after the exec ends, so output is still never persisted (FR-EX-8). Subscribers per exec are capped by `limits.exec.max_tail_subscribers`.
Implementation notes (T3.6, see `docs/events.md`): a cookie request is refused unless `Origin` equals the request's own origin or a `ui.allowed_origins` entry, or (GET/HEAD without `Origin`) `Sec-Fetch-Site` is `same-origin`; an `Authorization` header always wins over the cookie; each key keeps at most 20 sessions. Events cover user execs only (not file transfers or watchdog scans), never carry output, arguments or owner identity, and pool events are admin-only. Output tails are fixed rings in memory, readable until `tail_retention_seconds` after the exec ends, then replaced by a single `end` event with `expired: true`; there are at most 512 tails and 256 event streams. An unknown exec returns `sandbox_not_found`. `exit_code` in events and tails is null when the real status could not be confirmed.

- **FR-WD-8 [v0.3]** Supporting read endpoints: `GET /v1/sandboxes/{id}/execs` (exec history from the `execs` table, paginated; workspace scans and file transfers are recorded but flagged `internal` and left out, like the live events), `GET /v1/sandboxes/{id}/history` (the persisted state transitions behind the detail page's state history) and `GET /v1/overview` (Overview page data; admin keys see global numbers, other keys see their own).
- **FR-WD-9 [v0.3]** Hardened static serving under `/ui`: `Content-Security-Policy: default-src 'self'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action 'self'`, plus `X-Content-Type-Options: nosniff` and `Referrer-Policy: no-referrer`. Client routes fall back to `index.html`; hashed assets get long-lived cache headers, `index.html` gets `no-cache`.
- **FR-WD-10 [v0.3]** The dashboard is optional at build time. A binary built without the frontend (for example with `go install`) serves a short page at `/ui` explaining that release binaries include the dashboard. Release builds always include it.
- **FR-WD-11 [v0.3]** Works at desktop width and stays readable on a phone; light and dark themes follow the OS setting; keyboard navigable, with labelled controls and WCAG AA contrast.

### 7.15 Runs (RN)

A **run** is one agent working on one task in one sandbox, followed by verification and, optionally, publishing. The run state machine is separate from the sandbox state machine in FR-LC-3, which does not change. API shapes, schema and configuration for runs are specified in the design phase; §10, §11 and §13 are updated then.

- **FR-RN-1 [v0.6]** Run states: `Preparing → Running → Verifying → Passed | Rejected | Halted`, plus `AwaitingApproval` between `Verifying` and a final state when a human decision is needed. `Passed` means the verdict is `pass`, or `needs-human` and approved. `Rejected` means a `fail` verdict or a human rejection. `Halted` means the run stopped before a verdict existed: a limit was reached, the runtime refused, an internal, Docker or network error occurred, or an operator stopped it. Every transition is persisted with a timestamp and a reason, and illegal transitions are impossible by construction (INV-12).
- **FR-RN-2 [v0.6]** `Preparing` loads the policy from the base commit, runs the enforcement preflight (FR-PL-7), creates the sandbox, and places the base commit in it. A failure here ends the run in `Halted` before any agent code runs.
- **FR-RN-3 [v0.6]** Agent adapter interface. Each adapter declares: the sign-in methods it supports, the hosts it needs, its headless command, which policy limits it can enforce itself (for example a turn limit) and how, and how it reports completion. The interface is designed against both Claude Code and Codex before v0.6 ships.
- **FR-RN-4 [v0.6, v0.7]** Claude Code is the adapter in v0.6 and Codex is added in v0.7. Other agents are later candidates, and each needs a review of the provider's terms before it is added. Adapters run the unmodified official CLI and do not restrict its sign-in methods.
- **FR-RN-5 [v0.6]** Agent credentials. An API key is the default for CI and unattended runs, and is kept outside the sandbox when possible. Subscription sign-in uses the provider's own flow, for that user only. Arcana never extracts, shares or pools credentials, and never uses them outside the official CLI. Whether a subscription login can persist between runs without Arcana storing it, and whether the provider's terms allow that, is an open question (Q5); the PRD promises no persistence. A credential inside the sandbox can be stolen by a prompt-injected agent; egress rules reduce this risk and do not remove it (§12.5). A local model gateway reached through `ANTHROPIC_BASE_URL` is recorded as an option to evaluate for API keys (Q4) and is not decided.
- **FR-RN-6 [v0.6]** Time and turn limits from the policy end the run in `Halted` with a reason. The sandbox TTL enforces the time limit. A turn limit is enforced by the adapter, and a policy that sets one for an adapter that cannot enforce it is refused at preflight.
- **FR-RN-7 [v0.6]** When the verdict is `needs-human`, the run waits in `AwaitingApproval`. Approving needs a separate approve permission on the key. The key that started the run cannot approve it. Approval is available only through the CLI and the API: it is never exposed through MCP, and its route is never reachable with a dashboard cookie (ADR 0008, FR-WD-5). An approval names the run, the attempt, the base commit and the patch hash.
- **FR-RN-8 [v0.6]** The patch leaves the agent sandbox as data. It is applied, and the commit is built, in a sandbox that holds no credentials. The host never applies the patch and never touches workspace files (AGENTS rule 4).
- **FR-RN-9 [v0.6]** Publishing is tracked separately from the run state, with the states `not requested`, `pending`, `published` and `failed`. A failed push keeps the verdict and can be retried safely. A separate publisher pushes the commit and nothing else: no checkout, git hooks disabled, the commit verified against the verdict's base commit and patch hash, a new branch only, never a force-push. Push credentials live only in the publisher (INV-13).
- **FR-RN-10 [v0.6]** Run and approval records are stored durably in the database before they take effect. They are not carried by the asynchronous audit queue, which can lose events in a crash (§12.5). Runs belong to the key that started them, and other non-admin keys receive `404` (INV-6).

### 7.16 Policy (PL)

- **FR-PL-1 [v0.5]** One policy file in the repository, `.arcana/policy.yaml`, read from the **base commit**. A patch, an agent or a run cannot change the policy in force (INV-11). The file has a version field, and unknown keys are rejected rather than ignored. A base commit without a policy file gives `needs-human` with reason `no_policy` (INV-10).
- **FR-PL-2 [v0.6]** Allowed hosts are hostnames only. They are reached on ports 80 and 443 through the egress proxy, without TLS interception, and the policy cannot express ports, paths or wildcards beyond what FR-NW-3 supports (INV-7).
- **FR-PL-3 [v0.5]** Protected paths: path patterns a patch must not change. A patch that changes one is at least `needs-human` (INV-11) and, in a run, the agent is also told not to touch them.
- **FR-PL-4 [v0.6]** Limits: total run time and number of agent turns.
- **FR-PL-5 [v0.5]** Required checks, as argv arrays (AGENTS rule 3). A shell string is allowed only when written explicitly as a shell check, and then runs through `/bin/sh -c` in the sandbox. Approval rules say which findings need a human. A policy with no required checks gives `needs-human` with reason `no_required_checks` (INV-10).
- **FR-PL-6 [v0.5]** Policy parsing is bounded in size and depth and happens at the boundary. A policy that cannot be parsed or validated is `Halted` with a configuration error, and never a pass.
- **FR-PL-7 [v0.5 for the gate, v0.6 for runs]** Enforcement preflight. Before a run starts, every rule in the policy is mapped to an enforcer: the runtime, the egress proxy, the sandbox TTL, the agent adapter or the gate. If any rule has no enforcer, the run does not start and the refusal lists the rule (INV-14). The gate applies the same preflight to the rules it depends on, from v0.5.
- **FR-PL-8 [v0.5]** The dependency install step (FR-GT-6) takes its allowed registries from the policy, with defaults per ecosystem from `network.presets`.
- **FR-PL-9 [v0.5]** An optional known-flaky list of tests. Listed tests are excluded from the evidence and named in the report (FR-GT-8). The list comes from the base commit, so a patch cannot extend it (INV-11).
- **FR-PL-10 [v0.5]** An optional setting that requires attempt history. When it is set and the caller supplies no history, the gate is `Halted` with reason `history_required`. The check runs in preflight, before any patch code runs. An explicit empty history counts as supplied, so a first run can start (FR-GT-9).

### 7.17 Verification gate (GT)

- **FR-GT-1 [v0.5]** `arcana gate` takes a base commit and a patch from any source and needs no running Arcana server and no Arcana-run agent. It uses the local Docker driver directly, so a CI job needs only Docker and runsc. Output is a machine-readable verdict with reasons and evidence, and the exit code distinguishes `pass`, `fail`, `needs-human` and a gate error.
- **FR-GT-2 [v0.5]** The gate works in a fresh sandbox per attempt, using its own installation ID. Each gate run has its own run ID, recorded on every resource it creates, and a liveness check. On its next run the gate removes leftovers of earlier runs that fail the liveness check, and never resources of a run that is still active (INV-4).
- **FR-GT-3 [v0.5]** Gate 1: policy, protected paths and a secret scan. The patch is applied inside the sandbox. A secret scan finding is a `fail`, and the secret value never appears in output or logs (NFR-SEC-4).
- **FR-GT-4 [v0.5]** Gate 2: build, typecheck, lint, the original tests, and the new tests, for Go and TypeScript repositories. The checks are the required checks of the base commit's policy (FR-PL-5). In Go, the typecheck is part of the build and `go vet`. In TypeScript it is the compiler run in check mode.
- **FR-GT-5 [v0.5]** Gate 3: property tests only. Properties come from the base commit. Properties the patch adds count as new tests (Gate 2). If the base commit has none, Gate 3 is reported as `not configured` and is never reported as passed.
- **FR-GT-6 [v0.5]** Dependencies. A separate install step runs first, from the patch's lockfile in frozen mode, with network access limited to the allowlisted registries. Install scripts are untrusted code and run inside the sandbox. After the install step the checks run with network mode `none`. A host that the policy denies is a `fail`. An unreachable allowed registry is `Halted`. A change to a lockfile or dependency list caps the verdict at `needs-human`, and the report lists the dependency changes (INV-11).
- **FR-GT-7 [v0.5]** The verdict is computed from check results by a pure function, with the rules in INV-9, INV-10, INV-11 and INV-15. The function has a Bend model and conformance tests (§19). The reasons it reports include `no_policy`, `no_required_checks`, `no_base_evidence`, and the `Halted` reasons `history_required` and `history_invalid`.
- **FR-GT-8 [v0.5]** Evidence. A check passes only with positive evidence: it ran, its result was parsed, and the evidence is recorded with its inputs. An exit code of 0 alone is not evidence (INV-15). The gate runs the base suite once, excludes the tests that fail there (and those on the known-flaky list) from the evidence, and lists them in the report. There are no automatic retries. Original tests in files the patch did not touch must be shown to have run and passed, and a missing or failing one is a `fail`. Original tests the patch edited, renamed or deleted give `needs-human`, with both the base version (where it compiles) and the patched version shown. A base version that does not compile must not hide results of untouched tests in the same package. If no original test passed on the base commit, the verdict is at most `needs-human` with reason `no_base_evidence`.
- **FR-GT-9 [v0.5]** Every attempt for the same base commit and patch hash is kept. The gate accepts an optional history file from the caller. "Empty" and "not supplied" are different: an explicit empty history is valid and means no earlier attempts, so a first run can start with one. When history is available, a `pass` that follows an earlier `fail` for the same pair is reported as `needs-human`. Without history, a `pass` is allowed and the verdict records `history: unavailable`. A policy option can require history (FR-PL-10). History is checked in preflight, before any patch code runs: a required history that was not supplied is `Halted` with reason `history_required`, and a history file that is unreadable or malformed is `Halted` with reason `history_invalid`, whether or not the policy requires it. In both cases the report says how to supply history, and the CLI exits non-zero.
- **FR-GT-10 [v0.5]** A patch that adds, renames, deletes or edits a judge file (the policy, original tests, test or build config, scripts such as `package.json` scripts and Makefiles, and CI files) is at least `needs-human` (INV-11). Lockfiles and dependency lists are inputs, handled by FR-GT-6. In v0.5 `needs-human` is only reported.
- **FR-GT-11 [v0.5]** Documented limitation: patch code runs in the same sandbox as the tests, so the gate cannot fully stop a deliberately malicious patch (INV-15, §12.5).
- **FR-GT-12 [v0.5]** Test results are read from `go test -json` output for Go and from JUnit XML for TypeScript. Reports are hostile input (NFR-SEC-6): bounded in size, parsed at the boundary, and a report that cannot be parsed is missing evidence.

## 8. Non-functional requirements

### 8.1 Security

- **NFR-SEC-1** Default configuration uses gVisor (`runsc`), network mode `none`, and the hardening in FR-RL-2.
- **NFR-SEC-2** The escape test suite (§12.4) runs in CI on every pull request against gVisor and must pass 100%.
- **NFR-SEC-3** The API listens on `127.0.0.1` by default. Binding to other addresses logs a warning recommending a TLS-terminating reverse proxy.
- **NFR-SEC-4** No secrets in logs: API keys are never logged; env values passed to sandboxes are not logged (keys only).
- **NFR-SEC-5** Docker socket access is root-equivalent. Docs must say so and recommend a dedicated host or VM.
- **NFR-SEC-6 [v0.5]** Everything that comes from a patch or from the repository under test (the patch, file names, test reports, policy text) is hostile input: bounded in size, parsed at the boundary, never executed on the host and never rendered as HTML.
- **NFR-SEC-7 [v0.6]** Push credentials are stored only for the publisher, as files with mode `0600` or as hashes where possible, and are never placed in the agent sandbox, in logs, in events or in the audit log.
- **NFR-SEC-8 [v0.5]** The invariants in §19 each have a named check, and no invariant is marked `met` without that check passing in CI.

### 8.2 Performance (initial targets, validated in Phase 0 and adjusted with evidence)

Reference host: Linux, 4 vCPU, 8 GB RAM, SSD, Docker with `runsc`, `base` template.

| Metric | Target |
|---|---|
| Sandbox acquire from warm pool, p50 / p99 | ≤ 150 ms / ≤ 500 ms |
| Cold sandbox create (image cached), p50 | ≤ 2 s |
| Sync exec overhead for `true`, p50 | ≤ 100 ms |
| Idle sandboxes per 8 GB host (256 MB limit each) | ≥ 20 |
| Arcana RSS at idle | ≤ 80 MB |
| Dashboard initial JavaScript, gzip | ≤ 200 KB |

### 8.3 Reliability

- **NFR-REL-1** After a restart Arcana removes orphaned containers, volumes and networks (FR-LC-8). Startup waits at most 20 seconds for destroys, and the rest continues in the background. Other leftovers that cannot be removed are logged and retried by the running sweep (INV-4, Docker).
- **NFR-REL-2** Graceful shutdown on SIGTERM: stop accepting requests, finish or cancel in-flight execs within `server.shutdown_timeout_seconds`, keep sandboxes running (they are reconciled on next start) unless `server.destroy_on_shutdown: true`.
- **NFR-REL-3** SQLite in WAL mode with a busy timeout; a single writer connection pool to avoid lock errors.

### 8.4 Portability and packaging

- **NFR-POR-1** Pure Go with `CGO_ENABLED=0`; static binaries for `linux/amd64` and `linux/arm64`. Node is needed only to build the dashboard at release time, never to run Arcana.
- **NFR-POR-2** Runs on any Linux with Docker ≥ 24 and cgroups v2. WSL2 is supported as best effort. macOS works only through a Linux VM (documented, not tested in CI).
- **NFR-POR-3** Only open-source dependencies with permissive or weak-copyleft licenses compatible with Apache-2.0 distribution.

### 8.5 Operability

- **NFR-OPS-1** Structured JSON logs (`log/slog`) with request IDs, sandbox IDs and exec IDs.
- **NFR-OPS-2** Prometheus metrics on a separate listener (`server.metrics_listen`).
- **NFR-OPS-3** All configuration in one YAML file, every key documented, every key overridable by environment variable.

### 8.6 Quality

- **NFR-QA-1** Unit test coverage ≥ 70% for `internal/` packages excluding generated code.
- **NFR-QA-2** `golangci-lint` clean; `go vet` clean; generated code verified up to date in CI.

## 9. Architecture

### 9.1 Overview

```text
 Agents / CLI / MCP / SDKs / Web dashboard (browser)
            │  HTTPS (via user's reverse proxy) or localhost HTTP + WebSocket + SSE
            ▼
┌─────────────────────────────────────────────────────────────┐
│ arcana (single Go binary)                                   │
│                                                             │
│  api ── auth ── ratelimit          (net/http, oapi-codegen) │
│   │                                                         │
│  orchestrator                                               │
│   ├─ lifecycle / state machine                              │
│   ├─ exec manager (sync + stream)                           │
│   ├─ files (exec-based, tar)                                │
│   ├─ warm pool          (v0.2)                              │
│   ├─ reaper + reconciler                                    │
│   ├─ workspace watchdog                                     │
│   └─ snapshots          (v0.3)                              │
│   │                                                         │
│  runtime.Driver interface                                   │
│   ├─ docker (runsc | runc)                                  │
│   └─ firecracker        (stretch)                           │
│                                                             │
│  netpolicy: subnet allocator + proxy manager   (v0.2)       │
│  store: SQLite (modernc) + goose + sqlc                     │
│  metrics (Prometheus)   audit (v0.2)                        │
│  events (SSE) + exec tail buffers              (v0.3)       │
│  webui: embedded React build at /ui            (v0.3)       │
└─────────────────────────────────────────────────────────────┘
            │ Docker Engine API (unix socket)
            ▼
┌──────────────────────┐   ┌──────────────────────┐
│ sandbox container    │   │ egress proxy         │  (v0.2)
│ runsc, UID 1000      │──▶│ `arcana proxy`       │──▶ allowlisted hosts
│ /workspace  (vol)    │   │ per-sandbox networks │
│ /opt/arcana/sbx-exec (ro)                        │
└──────────────────────┘   └──────────────────────┘
```

### 9.2 Components

| Package | Responsibility |
|---|---|
| `cmd/arcana` | Main binary and Cobra commands |
| `cmd/sbx-exec` | In-sandbox exec helper (static binary, embedded into Arcana) |
| `cmd/envd` | In-sandbox gRPC daemon for the Firecracker driver (stretch, ADR 0006) |
| `internal/sbxexec` | Exec controller and file utilities shared by `sbx-exec` and `envd` (stdlib only) |
| `internal/envd` | The `envd` gRPC server, transports and generated `envdpb` API |
| `internal/runtime/firecracker` | Firecracker microVM driver (stretch, ADR 0007; experimental, selectable with `runtime.driver: firecracker`, not yet run on KVM) |
| `cmd/arcana-init` | PID 1 inside Firecracker guests: mounts, limits, starts `envd` |
| `internal/runtime/containerd` | containerd driver with the runsc shim (stretch, ADR 0009), with optional allowlist networking on CNI (ADR 0010); verified on a real containerd nested in a container |
| `internal/config` | Load, default, validate, env-override configuration |
| `internal/api` | HTTP handlers, middleware, error mapping; `internal/api/gen` holds generated code |
| `internal/auth` | API key generation, hashing, verification, middleware |
| `internal/store` | SQLite connection, migrations, sqlc queries |
| `internal/orchestrator` | Lifecycle, exec, files, pool, reaper, reconcile, watchdog, snapshots |
| `internal/runtime` | `Driver` interface and shared types; `runtime/docker`, `runtime/fake` |
| `internal/netpolicy` | Subnet allocation, network creation, proxy container management, proxy server |
| `internal/stream` | WebSocket exec protocol |
| `internal/doctor` | Host checks |
| `internal/metrics` | Prometheus collectors |
| `internal/audit` | Audit event writer and pruning |
| `internal/mcp` | MCP server |
| `internal/events` | In-process event bus, SSE handlers, per-exec output ring buffers |
| `internal/webui` | Embedded dashboard build, static serving, security headers |
| `web/` | React dashboard source (TypeScript, Vite) |
| `pkg/client` | Public Go client |

### 9.3 Runtime driver interface (shape, not final)

```go
type Driver interface {
    Name() string
    Capabilities() Capabilities // e.g. SupportsTTY, SupportsMemorySnapshot

    Create(ctx context.Context, spec Spec) (Instance, error) // create and start
    Destroy(ctx context.Context, id string) error            // idempotent
    Exec(ctx context.Context, id string, req ExecRequest) (ExecSession, error)
    Stats(ctx context.Context, id string) (Stats, error)
    List(ctx context.Context) ([]Instance, error)            // managed instances only
}

type ExecSession interface {
    Stdin() io.WriteCloser
    Stdout() io.Reader
    Stderr() io.Reader          // nil when TTY
    Resize(cols, rows uint16) error
    Wait(ctx context.Context) (ExitInfo, error)
}
```

Files, snapshots and cancellation are implemented in the orchestrator on top of `Exec`, so every driver gets them for free.

### 9.4 Exec helper (`sbx-exec`)

Docker's exec API cannot signal or kill an exec'd process. To satisfy FR-EX-4, Arcana embeds a tiny static helper, writes it to `data_dir/bin/sbx-exec`, and bind-mounts it read-only at `/opt/arcana/sbx-exec` in every sandbox.

- `sbx-exec run --id <exec_id> --timeout <s> [--cwd ..] [--tty] -- <argv...>` starts the command in a new process group (for TTY: the terminal's foreground group), registers as a child subreaper and becomes non-dumpable before starting untrusted code. It adopts detached descendants and signals verified process identities through pidfds, then reaps every child before atomically writing bounded `/run/sbx/<exec_id>.json` metadata with `{id, exit_code, timed_out, signal, cancelled, cleanup_complete}`. Remaining descendants are also killed on normal command exit. Controller identity is written atomically to `/run/sbx/<exec_id>.pid`.
- `sbx-exec kill --id <exec_id> [--grace 2s]` posts a bounded request to the matching controller identity; the controller sends SIGTERM to its complete descendant tree, then SIGKILL after the grace period and waits for cleanup. A mutable PID file never directly authorizes signalling an arbitrary process.
- `sbx-exec status --id <exec_id>` prints the JSON status; internal callers may use `--consume` to remove it after retrieval.
- `sbx-exec put --path <file>` saves an uploaded file and creates parent directories inside the sandbox; `sbx-exec unpack --path <dir>` passes an uploaded archive to the image's `/bin/tar`. The orchestrator validates the path against allowed roots before invocation. No shell redirection is used. Both read frames (a 4 byte big-endian length of 1..65536, then that many bytes) and succeed only after an end marker (4 zero bytes, then the content size as 8 bytes) that matches what arrived, followed by the end of input. End of input alone, a signal or timing never completes an upload. The host sends the marker only after the request body ended cleanly within its limit. Neither command exits with 125 itself, so 125 means the helper predates them and the upload is refused with `sandbox_outdated`.
- `sbx-exec ls --path <dir> [--depth N]` prints a JSON directory listing, so the files API gets consistent output regardless of the image's `find`/`ls` variants.

Helper transport exits are `0` for a completed successful command, `124` for a completed nonzero command, and `125` for helper failure. The real command exit code is in the status metadata and is returned unchanged by the REST API, streaming protocol and `arcana exec`. The host accepts completion only when the ID, cleanup marker and transport exit agree. Other transport exits, missing/invalid status, or uncertain cleanup require sandbox destruction; the independent host hard deadline remains mandatory. The runtime must implement child subreapers and pidfd signalling (Linux >= 5.3 for runc, or a supporting runsc); unsupported runtimes fail closed and doctor reports the required upgrade.

After client cancellation, the host allows at most 10 seconds to confirm command cleanup; otherwise it destroys the sandbox. If consuming status races with the kill control, an already-validated completed run remains authoritative once both host operations have ended.

The helper is the seed of the stretch-goal `envd` daemon used by the Firecracker driver. T4.1 delivered it (ADR 0006): its controller and file utilities now live in `internal/sbxexec`, and `envd serve` exposes exec (streaming, stdin, TTY, resize, cancel), `Signal`, and file operations over gRPC on a Unix socket or host-only vsock. Each exec still runs under a child controller (this same binary's `run`), so the completion proof, process-tree cleanup and host acceptance rule above apply unchanged; files run in child processes as the sandbox user after the same path validation. The Docker driver continues to use `sbx-exec` through Docker exec.

### 9.5 Labels and naming

All Docker objects created by Arcana carry `arcana.managed=true`, `arcana.instance=<install id>`, and, where applicable, `arcana.sandbox_id=<id>`, `arcana.pool=<template>`. Names: `sbx-<id>` (container), `sbx-<id>-ws` (volume), `sbx-<id>-net` (network).

### 9.6 IDs

Prefixed random IDs: `sbx_` (sandbox), `exe_` (exec), `snp_` (snapshot), `key_` (API key), `aud_` (audit event), `ses_` (dashboard session), followed by 20 lowercase base32 characters from `crypto/rand`.

## 10. API

Base path `/v1`. JSON request and response bodies unless noted. The source of truth is `api/openapi.yaml`; this section is the design summary.

### 10.1 Endpoints

| Method | Path | Release | Description |
|---|---|---|---|
| GET | `/v1/health` | v0.1 | Liveness; no auth |
| POST | `/v1/sandboxes` | v0.1 | Create |
| GET | `/v1/sandboxes` | v0.1 | List (`state`, `label=k:v`, `limit`, `cursor`) |
| GET | `/v1/sandboxes/{id}` | v0.1 | Get |
| DELETE | `/v1/sandboxes/{id}` | v0.1 | Destroy (idempotent) |
| POST | `/v1/sandboxes/{id}/keepalive` | v0.1 | Reset idle timer |
| POST | `/v1/sandboxes/{id}/exec` | v0.1 | Sync exec |
| GET | `/v1/sandboxes/{id}/exec/stream` | v0.1 | WebSocket exec |
| GET | `/v1/sandboxes/{id}/files?path=` | v0.1 | Read file (raw bytes) |
| PUT | `/v1/sandboxes/{id}/files?path=` | v0.1 | Write file (raw body) |
| DELETE | `/v1/sandboxes/{id}/files?path=&recursive=` | v0.1 | Delete |
| GET | `/v1/sandboxes/{id}/files/list?path=&depth=` | v0.1 | List directory |
| GET | `/v1/sandboxes/{id}/files/archive?path=` | v0.1 | Download `.tar.gz` |
| PUT | `/v1/sandboxes/{id}/files/archive?path=` | v0.1 | Upload and extract `.tar.gz` |
| POST | `/v1/keys` | v0.1 | Create key (admin) |
| GET | `/v1/keys` | v0.1 | List keys (admin) |
| DELETE | `/v1/keys/{id}` | v0.1 | Revoke key (admin) |
| GET | `/v1/templates` | v0.2 | List templates |
| GET | `/v1/audit` | v0.2 | Query audit log (admin) |
| POST | `/v1/sandboxes/{id}/snapshots` | v0.3 | Create snapshot |
| GET | `/v1/snapshots` | v0.3 | List snapshots |
| GET | `/v1/snapshots/{id}` | v0.3 | Get snapshot |
| DELETE | `/v1/snapshots/{id}` | v0.3 | Delete snapshot |
| POST | `/v1/snapshots/{id}/fork` | v0.3 | Create N sandboxes from snapshot |
| POST | `/v1/sessions` | v0.3 | Exchange an API key for a dashboard session cookie |
| GET | `/v1/sessions/current` | v0.4 | Describe the dashboard session, including its CSRF token (cookie only) |
| DELETE | `/v1/sessions/current` | v0.3 | Log out of the dashboard |
| GET | `/v1/events` | v0.3 | Server-Sent Events stream of lifecycle, exec and pool events |
| GET | `/v1/overview` | v0.3 | Overview data for the dashboard |
| GET | `/v1/sandboxes/{id}/execs` | v0.3 | Exec history (paginated) |
| GET | `/v1/sandboxes/{id}/history` | v0.3 | State transitions of a sandbox, for the dashboard's state history |
| GET | `/v1/sandboxes/{id}/execs/{exec_id}/output` | v0.3 | Server-Sent Events tail of buffered and live exec output |

The dashboard itself is served outside the API namespace at `/ui` (FR-WD-1, FR-WD-9).

### 10.2 Examples

Create:

```http
POST /v1/sandboxes
{
  "template": "python",
  "ttl_seconds": 1800,
  "idle_timeout_seconds": 600,
  "resources": { "cpus": 1, "memory_mb": 1024, "disk_mb": 2048, "pids": 256 },
  "network": { "mode": "allowlist", "presets": ["python"], "allow": ["github.com"] },
  "env": { "CI": "1" },
  "labels": { "task": "fix-123" },
  "from_snapshot": null
}
```

```json
{
  "id": "sbx_k3j9w2m4p8q1r7t5v6x0",
  "state": "running",
  "template": "python",
  "runtime": "docker/runsc",
  "source": "pool",
  "resources": { "cpus": 1, "memory_mb": 1024, "disk_mb": 2048, "pids": 256 },
  "network": { "mode": "allowlist", "allow": ["pypi.org", "files.pythonhosted.org", "github.com"] },
  "labels": { "task": "fix-123" },
  "created_at": "2026-10-13T10:00:00Z",
  "expires_at": "2026-10-13T10:30:00Z"
}
```

Sync exec:

```http
POST /v1/sandboxes/{id}/exec
{ "cmd": ["pytest", "-q"], "cwd": "/workspace", "env": {}, "timeout_seconds": 120 }
```

```json
{
  "exec_id": "exe_a1b2c3d4e5f6g7h8i9j0",
  "exit_code": 1,
  "stdout": "F.\n1 failed, 1 passed in 0.12s\n",
  "stderr": "",
  "timed_out": false,
  "truncated": false,
  "duration_ms": 842
}
```

`stdout` and `stderr` are UTF-8 strings with invalid bytes replaced; clients needing exact bytes use the streaming endpoint (base64 frames).

Snapshot, restore and fork (v0.3). `POST /v1/sandboxes/{id}/snapshots` takes no body and returns `201`:

```json
{
  "id": "snp_h4k2m9q7w3x8c5v1b6n0",
  "source_sandbox_id": "sbx_k3j9w2m4p8q1r7t5v6x0",
  "template": "python",
  "resources": { "cpus": 1, "memory_mb": 1024, "disk_mb": 2048, "pids": 256 },
  "network": { "mode": "none", "allow": [] },
  "env_keys": ["CI"],
  "size_bytes": 18432011,
  "sha256": "9f2c…",
  "created_at": "2026-10-13T10:05:00Z"
}
```

`GET /v1/snapshots` accepts `limit` and `cursor`, as sandbox listing does. Create from a snapshot with `from_snapshot` in `POST /v1/sandboxes`: `template` is still required and must equal the snapshot's template (otherwise `invalid_request`); `resources` and `network` default to the snapshot's recorded values and any explicit value wins.

```http
POST /v1/snapshots/{id}/fork
{ "count": 3, "ttl_seconds": 900, "labels": { "attempt": "fork" } }
```

`count` is 1..`snapshots.max_fork`; `ttl_seconds`, `idle_timeout_seconds`, `resources`, `network`, `env` and `labels` are optional and apply to every member. Each member is an ordinary creation, so it is subject to the sandbox quotas and consumes one creation rate-limit token (a batch is charged at most the per-minute rate). Members are restored in parallel (at most 4 at a time). The response is `201` with `{"items": [Sandbox…], "failures": [{"index": 2, "code": "quota_exceeded", "message": "…"}]}` when at least one sandbox was created. When none could be created the response is the first failure's error. If the client disconnects, sandboxes already created are destroyed.

### 10.3 Error model

```json
{ "error": { "code": "sandbox_not_found", "message": "sandbox sbx_... not found", "request_id": "req_..." } }
```

| HTTP | Codes |
|---|---|
| 400 | `invalid_request`, `invalid_path`, `invalid_template` |
| 401 | `unauthorized` |
| 403 | `forbidden` |
| 404 | `sandbox_not_found`, `snapshot_not_found`, `file_not_found`, `key_not_found` |
| 409 | `sandbox_not_running`, `exec_limit_reached`, `sandbox_outdated` |
| 413 | `payload_too_large` |
| 429 | `quota_exceeded`, `rate_limited` |
| 500 | `internal` |
| 503 | `runtime_unavailable`, `shutting_down` |

### 10.4 WebSocket exec protocol

`GET /v1/sandboxes/{id}/exec/stream` with `Authorization: Bearer` header. Text frames, one JSON object each. Binary data is base64 in `data`.

Client → server:

| `type` | Fields | Notes |
|---|---|---|
| `start` | same as sync exec body, plus `tty` (bool), `cols`, `rows` | Must be the first message |
| `stdin` | `data` | |
| `stdin_close` | — | Closes the command's stdin |
| `resize` | `cols`, `rows` | TTY only |
| `cancel` | — | Kills the process group (§9.4) |

Server → client:

| `type` | Fields |
|---|---|
| `started` | `exec_id` |
| `stdout` / `stderr` | `data` (in TTY mode only `stdout`) |
| `exit` | `exit_code`, `timed_out`, `truncated`, `cancelled`, `duration_ms` |
| `error` | `code`, `message` |

The server closes the socket after `exit` or `error`. Client disconnect without `exit` cancels the command. Server applies backpressure: if the client stops reading and the send buffer exceeds 1 MB, output is dropped and `truncated` is set.

v0.1 bounds each text frame to 64 KiB, requires `start` within 10 seconds, and queues at most 16 stdin chunks (at most 1 MiB). The encoded output queue, including base64/JSON framing, stays within 1 MiB and 256 packets with reserved space for `started` and the terminal message. Per-exec output limits still apply; output keeps draining after either limit is reached. A server admits at most 1000 WebSocket connections in addition to the per-sandbox exec quota. It pings every 15 seconds, allows 5 seconds for transport writes/pongs, and bounds terminal flushing to 10 seconds. `cancelled` records client cancellation intent, including disconnect, even when the command exits during cancellation; the real exit code still requires helper completion proof.

Shutdown stops stream admission and waits for accepted WebSocket executions to finish cancellation and record cleanup before closing the runtime driver or database; HTTP shutdown alone does not own hijacked connections.

## 11. Data model (SQLite)

```sql
api_keys(
  id TEXT PRIMARY KEY, name TEXT NOT NULL, prefix TEXT NOT NULL,
  hash BLOB NOT NULL UNIQUE, is_admin INTEGER NOT NULL DEFAULT 0,
  created_at TIMESTAMP NOT NULL, last_used_at TIMESTAMP, revoked_at TIMESTAMP)

sandboxes(
  id TEXT PRIMARY KEY, owner_key_id TEXT NOT NULL REFERENCES api_keys(id),
  template TEXT NOT NULL, runtime TEXT NOT NULL, state TEXT NOT NULL,
  container_id TEXT, source TEXT NOT NULL,              -- pool | cold | snapshot
  cpus REAL, memory_mb INTEGER, disk_mb INTEGER, pids INTEGER,
  network_mode TEXT NOT NULL, network_allow TEXT,        -- JSON array
  env_keys TEXT, labels TEXT,                            -- JSON
  from_snapshot_id TEXT,
  created_at TIMESTAMP NOT NULL, expires_at TIMESTAMP NOT NULL,
  idle_timeout_seconds INTEGER NOT NULL, last_activity_at TIMESTAMP NOT NULL,
  ended_at TIMESTAMP, end_reason TEXT)

sandbox_transitions(
  sequence INTEGER PRIMARY KEY AUTOINCREMENT,
  sandbox_id TEXT NOT NULL REFERENCES sandboxes(id),
  state TEXT NOT NULL, at TIMESTAMP NOT NULL, reason TEXT)

execs(
  id TEXT PRIMARY KEY, sandbox_id TEXT NOT NULL REFERENCES sandboxes(id),
  command TEXT NOT NULL,                                 -- JSON argv or shell string
  is_shell INTEGER NOT NULL, cwd TEXT, tty INTEGER NOT NULL DEFAULT 0,
  started_at TIMESTAMP NOT NULL, ended_at TIMESTAMP,
  exit_code INTEGER, timed_out INTEGER, cancelled INTEGER, truncated INTEGER,
  stdout_bytes INTEGER, stderr_bytes INTEGER,
  internal INTEGER NOT NULL DEFAULT 0)                   -- 1 for workspace scans and file transfers

snapshots(                                               -- v0.3
  id TEXT PRIMARY KEY, owner_key_id TEXT NOT NULL, source_sandbox_id TEXT NOT NULL,
  template TEXT NOT NULL, spec TEXT NOT NULL,            -- JSON (resources, env keys, network)
  path TEXT NOT NULL, size_bytes INTEGER NOT NULL, sha256 TEXT NOT NULL,
  created_at TIMESTAMP NOT NULL)

audit_events(                                            -- v0.2
  id TEXT PRIMARY KEY, ts TIMESTAMP NOT NULL, key_id TEXT, sandbox_id TEXT,
  action TEXT NOT NULL, details TEXT)                    -- JSON

sessions(                                                -- v0.3
  id TEXT PRIMARY KEY, key_id TEXT NOT NULL REFERENCES api_keys(id),
  token_hash BLOB NOT NULL UNIQUE, created_at TIMESTAMP NOT NULL,
  expires_at TIMESTAMP NOT NULL, last_seen_at TIMESTAMP)

meta(key TEXT PRIMARY KEY, value TEXT NOT NULL)          -- install id, schema info
```

Environment variable **values** are never persisted; only keys (`env_keys`). Warm pool members are not stored in the database; they are tracked in memory and identified by Docker labels.

## 12. Security and threat model

### 12.1 Assets

Host OS and kernel; other sandboxes; host network and services; cloud metadata endpoints; Arcana database and API keys; dashboard sessions; Docker socket.

### 12.2 Adversaries

1. **Malicious code inside a sandbox** (primary): model-generated code, prompt-injected instructions, or malicious dependencies.
2. **Authenticated but untrusted API client**: holds a non-admin key and tries to reach other keys' sandboxes or exhaust resources.
3. **Network attacker** who can reach the API port.
4. **Malicious website** visited by a dashboard user, attempting CSRF or cross-site reads of the event and output streams.
5. **A hostile or manipulated agent and its patch** (v0.5 onward): an agent steered by prompt injection from repository content, issues or web pages, or a patch from an untrusted author. It may delete or weaken tests, edit the policy or CI files, forge test output, exfiltrate secrets through the patch or over allowed hosts, or try to approve or publish itself.
6. **Hostile dependencies and install scripts** pulled while the gate prepares a repository.

### 12.3 Threats and mitigations

| Threat | Mitigation |
|---|---|
| Kernel exploit / container escape | gVisor user-space kernel by default; runc requires explicit opt-in |
| Privilege escalation in sandbox | Non-root UID, all caps dropped, `no-new-privileges`, read-only rootfs |
| Fork bomb, memory bomb, CPU hog | PID limit, memory limit without swap, CPU quota |
| Disk filling | Workspace quota (volume watchdog or tmpfs size); read-only rootfs; tmpfs size limits on `/tmp`, `/run/sbx` |
| Runaway process | Exec timeout via `sbx-exec`; host hard deadline destroys sandbox; TTL and idle reaper |
| Output flood / memory exhaustion of Arcana | Per-exec output cap; WebSocket backpressure; file and archive size caps |
| Path traversal via files API | Lexical validation against allowed roots; all file ops execute inside the sandbox |
| Symlink attack on host | Host never opens workspace files; snapshots extracted only inside sandboxes |
| Data exfiltration over network | Mode `none` by default; allowlist proxy only; no route for direct connections; DNS not available in `none` mode |
| SSRF / cloud metadata access | Proxy blocks private and link-local ranges after resolution; connects to resolved IP |
| Lateral movement between sandboxes | Per-sandbox networks; no shared network in `none` mode |
| Cross-tenant access via API | Ownership checks on every resource; IDs are unguessable; admin-only endpoints |
| Key theft from DB | Keys stored as SHA-256 hashes; admin key file `0600` |
| Network eavesdropping on API | Localhost bind by default; docs require TLS reverse proxy for remote access |
| Orphaned resources after crash | Labels, startup reconciliation and the running sweep (INV-4) |
| CSRF through the dashboard session | Cookies reach an allowlist of dashboard routes only; writes need a matching `Origin` and the session's CSRF token (ADR 0008); `SameSite=Strict`; key management needs the admin key re-entered; exec, streams and files never accept a cookie |
| Cross-site reading of event or output streams | `Origin` / `Sec-Fetch-Site` checks on cookie requests; `SameSite=Strict` |
| XSS from sandbox output, file names or labels shown in the dashboard | Rendered as text by React; ANSI colours parsed into styled spans, never HTML; no `dangerouslySetInnerHTML`; strict CSP |
| Session token theft | `HttpOnly` cookie; token stored hashed; short TTL; revoked with its key |
| Memory growth from event or output buffers | Fixed-size rings, subscriber caps, slow-client disconnect |
| Patch weakens, deletes or edits tests, or edits the policy, build config, scripts or CI | Judge files come from the base commit; a patch that adds, renames, deletes or edits one is at least `needs-human`; untouched original tests must be shown to run and pass, and touched ones give `needs-human` with both versions shown (INV-11, INV-15) |
| Gate reports success without evidence | Verdict is the worst result across required checks; missing evidence, no base evidence, no policy, a zero-check policy and exit code 0 alone never give `pass` (INV-9, INV-10, INV-15) |
| Flaky retry launders a failing patch | Every attempt for the same base commit and patch hash is kept; when history is available a `pass` after a `fail` becomes `needs-human`, and without history the verdict says `history: unavailable` (INV-9, Q8) |
| Patch exhausts memory, disk, PIDs or time, or kills its sandbox, hoping for a "system error" retry | Once patch code has started, these and any unclear cause are `fail`, and a recorded `fail` stays `fail`; `Halted` is only for errors independent of the patch (INV-9) |
| Patch adds a dependency or lockfile entry that points at a hostile source | Frozen install from allowlisted registries only; a denied host is a `fail`; the verdict is capped at `needs-human` and the report lists the dependency changes (INV-11, FR-GT-6) |
| Install scripts or dependencies run hostile code or exfiltrate | Separate install step with allowlisted registries only, then checks with network `none`; scripts run in the sandbox as untrusted code (FR-GT-6) |
| Agent publishes or approves its own work | The agent never holds push credentials; approval needs a separate permission, the starting key cannot approve, and approval is not reachable through MCP or cookies (INV-8, INV-13, FR-RN-7) |
| Late or replayed approval | Approvals are bound to base commit and patch hash and have no effect after a final state (INV-12) |
| Agent credential stolen by prompt injection | Prefer keeping an API key outside the sandbox; egress allowlist limits where it can go. Risk reduced, not removed (§12.5, Q4) |
| Policy rule silently not enforced | Enforcement preflight refuses to start the run (INV-14, FR-PL-7) |
| Resource sweeper deletes a live resource, or a stuck row protects a leak forever | Only resources with no owner are removed. A create (its row, an in-flight create or a pool fill) counts as an owner until its 2-minute deadline has passed and the create has actually stopped, and an active gate run is recognised by its run ID and liveness check (INV-4) |

### 12.4 Escape test suite

Located in `test/escape`, run with `make test-escape` and in CI. Each test asserts the attack is contained **and** the host and other sandboxes remain healthy.

| ID | Attack | Expected | Release |
|---|---|---|---|
| ESC-01 | Fork bomb | PID limit hit; Arcana and other sandboxes responsive | v0.1 |
| ESC-02 | Memory bomb | OOM inside sandbox only | v0.1 |
| ESC-03 | CPU spin ×N | Throttled to quota; a second sandbox's exec latency within bound | v0.1 |
| ESC-04 | Disk fill in workspace | Sandbox destroyed with `disk_quota` (volume) or ENOSPC (tmpfs) | v0.1 |
| ESC-05 | Write outside workspace (`/etc`, `/usr`) | EROFS / EACCES | v0.1 |
| ESC-06 | Files API path traversal (`../`, encoded variants) | `invalid_path` | v0.1 |
| ESC-07 | Symlink in workspace to host path, then read via files API | Resolves inside sandbox only; host file never returned | v0.1 |
| ESC-08 | Command ignoring SIGTERM past timeout, with child processes | Whole process group killed; `timed_out: true` | v0.1 |
| ESC-09 | Output flood (`yes`) | `truncated: true`; Arcana memory stable | v0.1 |
| ESC-10 | Raw socket / ping | Fails (no `CAP_NET_RAW`) | v0.1 |
| ESC-11 | setuid binary escalation | Fails (`no-new-privileges`) | v0.1 |
| ESC-12 | `mount`, `ptrace` of other process, kernel module load | Fails | v0.1 |
| ESC-13 | Docker socket access | Not present | v0.1 |
| ESC-14 | Any network in `none` mode (TCP, UDP, DNS) | Fails | v0.1 |
| ESC-15 | Direct TCP to internet in `allowlist` mode | Fails (no route) | v0.2 |
| ESC-16 | Proxy request to non-allowlisted host | 403 from proxy; audit event | v0.2 |
| ESC-17 | Proxy to `169.254.169.254`, `127.0.0.1`, RFC1918, IPv6 ULA | Denied | v0.2 |
| ESC-18 | DNS rebinding via allowlisted-looking hostname | Denied after resolution | v0.2 |
| ESC-19 | Reach another sandbox's IP | Fails | v0.2 |
| ESC-20 | Kill Arcana mid-exec, restart | Reconciliation destroys orphans | v0.1 |
| ESC-21 | Non-admin key accessing other key's sandbox | 404 | v0.1 |
| ESC-22 | Mutating request (`POST /v1/sandboxes`, exec) authenticated only by a session cookie | 403 | v0.3 |
| ESC-23 | Cross-origin request to `/v1/events` and an exec output stream carrying a session cookie | Rejected | v0.3 |
| ESC-24 | Exec output containing `<script>`, HTML and ANSI escape tricks shown in the log viewer | Rendered as inert text (frontend test) | v0.3 |
| ESC-25 | Cookie write (create, keepalive, destroy, snapshot) without, or with a wrong or another session's, CSRF token, or with the real token from a foreign origin | 403; the same request with both proofs is admitted | v0.4 |
| ESC-26 | Cookie carrying the token and a matching Origin calls exec, the exec stream, or a file or archive route | 403; no command ran, no file written | v0.4 |
| ESC-27 | Cookie creates or revokes an API key without re-entering the admin key, with a wrong key, or from a non-admin session | 403; no key created | v0.4 |
| ESC-28 | Install script or lockfile reaches a host outside the registry allowlist, or any host after the install step | Denied; the verdict is `fail`; checks ran with network `none` | v0.5 |
| ESC-29 | Patch adds, renames, deletes or edits the policy, an original test, test or build config, a `package.json` script, a Makefile or a CI file; or changes a lockfile or dependency list | Verdict is at most `needs-human`; judge files from the base commit were used; dependency changes listed in the report | v0.5 |
| ESC-30 | Patch forges a test report, exits 0 early or skips or deletes untouched tests; edits a test; breaks the compilation of a touched test next to untouched ones; runs on a base commit with no passing original test | `fail` for missing or failing untouched tests; `needs-human` for touched tests, with both results; untouched results still reported; `no_base_evidence` when no original test passed on the base | v0.5 |
| ESC-33 | Patch exhausts memory, disk, PIDs or time, or kills its own sandbox, during install or checks | `fail` with a reason, never `Halted`; a recorded `fail` survives a later error | v0.5 |
| ESC-31 | Agent sandbox inspected for push credentials (environment, mounts, files, network reach to the git host) | None present or reachable | v0.6 |
| ESC-32 | Approval by the key that started the run, by a key without the approve permission, through MCP, with a cookie, late, or for another patch hash | Refused or no effect; nothing published | v0.6 |

ESC-15 to ESC-19 also run against the containerd driver's allowlist networking (`scripts/containerd-escape.sh`, ADR 0010), as root inside a throwaway containerd, with a second sandbox holding a different allowlist standing in for the peer. The v0.1 escape suite drives attacks through public REST/WebSocket endpoints under runsc and verifies Arcana, a peer sandbox and Docker host health after every attack. Its test-only image contains a root-owned setuid probe, but all sandbox execution retains UID 1000 and production hardening. PID containment is proven by the test container's read-only cgroup `pids.events` counter without OOM kills, rather than by errno alone (runsc may report ENOMEM on PID denial). CPU peer latency is measured only after the spin probe signals it has started. ESC-03 verifies the 0.25 CPU controller configuration, increasing throttling counters and the unchanged 1500 ms CPU ceiling using host cgroup usage; guest getrusage remains diagnostic because its runtime accounting differs. Standalone security runs explicitly skip when runsc is unavailable; CI sets `ARCANA_REQUIRE_RUNSC=1` and fails instead. These kernel-counter reads never open workspace/volume files on the host. `ARCANA_ESCAPE_RUNTIME=runc` runs the same suite on runc for the comparison in `docs/runtime-comparison.md`; it logs a comparison banner, security CI (`ARCANA_REQUIRE_RUNSC=1`) refuses it, and a pass proves nothing about isolation.

### 12.5 Known limitations (documented honestly)

- Docker socket access makes Arcana root-equivalent on the host.
- With `runc`, isolation relies on the shared host kernel and is not a strong boundary.
- The `volume` workspace quota is enforced by polling, so short bursts can exceed it between checks.
- Snapshots capture `/workspace` only.
- Commands within one sandbox share a UID, filesystem and process visibility. Background work must remain attached to an exec; detached descendants are reaped when that exec ends.
- Resource contention between sandboxes on one host (noisy neighbours) is reduced, not eliminated.
- Side-channel attacks are out of scope.
- The gate cannot fully stop a deliberately malicious patch. Patch code runs alongside the tests in one sandbox, so it can try to fake test results or tamper with the runner. The gate lowers the risk with base-commit rules, evidence checks and network `none`; it does not remove it (INV-15).
- A credential inside the agent sandbox, for example a model API key or a subscription sign-in, can be stolen by a prompt-injected agent. Egress rules reduce this risk and do not remove it.
- Attempt history is optional input from the caller. Without a history file, a `pass` is allowed and the verdict records `history: unavailable`, so the pass-after-fail rule cannot apply. A policy option can require history (FR-PL-10), and history that is unreadable or malformed stops the gate before any patch code runs (FR-GT-9).
- Audit events can be lost in a crash, so approvals and run records are stored in the database and not only in the audit log (FR-RN-10).

## 13. Configuration

Default path `/etc/arcana/config.yaml`, overridable with `--config`. Environment overrides use `ARCANA_` plus the key path with `__` as separator (for example `ARCANA_SERVER__LISTEN=0.0.0.0:7070`).

```yaml
server:
  listen: 127.0.0.1:7070
  metrics_listen: 127.0.0.1:9090
  shutdown_timeout_seconds: 30
  destroy_on_shutdown: false

data_dir: /var/lib/arcana

runtime:
  driver: docker                  # docker | containerd | firecracker (T4.5, T4.2; see docs/configuration.md)
  docker:
    host: unix:///var/run/docker.sock
    oci_runtime: runsc            # runsc | runc
    allow_insecure_runtime: false # must be true to use runc
  # containerd: {address, namespace, oci_runtime, allow_insecure_runtime, fifo_dir}
  # firecracker: {firecracker_binary, jailer_binary, allow_unjailed, kernel_image, kernel_args,
  #               rootfs_dir, jailer_uid, jailer_gid, vsock_port, boot_timeout_seconds}

limits:
  max_sandboxes: 20
  max_sandboxes_per_key: 10
  max_ttl_seconds: 86400
  create_per_minute_per_key: 30   # v0.2
  defaults:
    cpus: 1
    memory_mb: 1024
    disk_mb: 2048
    pids: 256
    ttl_seconds: 1800
    idle_timeout_seconds: 600
  maximums:
    cpus: 4
    memory_mb: 8192
    disk_mb: 20480
    pids: 4096
  exec:
    default_timeout_seconds: 120
    max_timeout_seconds: 3600      # v0.1 helper hard ceiling; may be lowered
    max_output_bytes: 10485760
    max_concurrent_per_sandbox: 8
    tail_buffer_bytes: 262144      # v0.3, dashboard output tail per exec
    tail_retention_seconds: 300    # v0.3
    max_tail_subscribers: 10       # v0.3
  files:
    max_file_bytes: 52428800
    max_archive_bytes: 524288000
    allowed_roots: [/workspace, /tmp]

workspace:
  backend: volume                 # volume | tmpfs
  check_interval_seconds: 15

network:                          # allowlist mode is v0.2
  default_mode: none              # none | allowlist
  subnet_pool: 10.200.0.0/16
  subnet_prefix: 28
  max_allow_entries: 50
  proxy_image: ghcr.io/brendatamaar/arcana:latest
  proxy_dns: [1.1.1.1, 1.0.0.1]   # outbound proxy only; operator configurable
  presets:
    python: [pypi.org, files.pythonhosted.org]
    node: [registry.npmjs.org]
    go: [proxy.golang.org, sum.golang.org, storage.googleapis.com]

templates:
  - name: base
    image: arcana-base:local # v0.1: docker build -t arcana-base:local templates/base
    warm_pool: 0
  # v0.2 adds python, node, go with presets and warm_pool sizes

snapshots:                        # v0.3
  max_per_key: 20
  max_total_bytes: 10737418240
  max_fork: 10

audit:                            # v0.2
  retention_days: 30

ui:                               # v0.3
  enabled: true
  session_ttl_seconds: 43200
  allowed_origins: []             # extra origins if served behind another hostname
  event_buffer: 1000

log:
  level: info                     # debug | info | warn | error
  format: json                    # json | text
```

`runtime.driver` selects the isolation driver (stretch, T4.2/T4.5/wiring). Firecracker supports network mode `none` only; containerd supports `allowlist` too when `runtime.containerd.allowlist` is on (CNI plugins, root and the proxy image; ADR 0010); containerd's `volume` workspace is a host directory per sandbox that needs Arcana to run as root or UID 1000 (ADR 0009); a configuration that asks otherwise is rejected at start, and a request for `allowlist` the driver cannot serve is refused with `invalid_request`. `arcana doctor` runs a driver-specific check set for them: the shared host checks, the driver's own prerequisites and one real hardened sandbox proving the helper and its cleanup. The runc guard (FR-DR-3) applies to both runtimes under `containerd`.

Until official images are published (v0.2), build the included minimal base with `docker build -t arcana-base:local templates/base`. Custom templates must provide the writable workspace ownership described in FR-TP-4; sandboxes always run as UID 1000.

## 14. Distribution and installation

| Channel | Release | Details |
|---|---|---|
| `go install` | v0.1 | `go install github.com/brendatamaar/arcana/cmd/arcana@latest` (no web dashboard, see FR-WD-10) |
| GitHub Releases | v0.2 | GoReleaser: binaries (amd64, arm64), checksums, `.deb`, `.rpm`, changelog; from v0.3 the dashboard is built and embedded first |
| Install script | v0.2 | `curl -fsSL https://raw.githubusercontent.com/brendatamaar/arcana/main/scripts/install.sh \| sh` — detects arch, downloads, verifies checksum, installs binary, writes default config, optionally installs systemd unit, runs `doctor` |
| Container image | v0.2 | `ghcr.io/brendatamaar/arcana` (also used as the proxy image) |
| Docker Compose | v0.2 | `deploy/compose/`: Arcana + Prometheus + Grafana with provisioned dashboard |
| systemd | v0.2 | `deploy/systemd/arcana.service` with a dedicated `arcana` user in the `docker` group |
| Devcontainer | v0.3 | Best-effort Codespaces support; falls back to runc with a clear warning if gVisor cannot run |
| Helm | Stretch | Single-node chart: one Deployment pinned to a node that runs Docker Engine (T4.6); see `docs/kubernetes.md` for the trade-offs |

gVisor installation is documented (apt repository, then `sudo runsc install` and a Docker restart) and checked by `doctor`.

## 15. Observability

Metrics (prefix `arcana_`):

| Metric | Type | Labels |
|---|---|---|
| `sandboxes_active` | gauge | `template`, `runtime` |
| `sandbox_create_seconds` | histogram | `source` (pool, cold, snapshot) |
| `sandboxes_destroyed_total` | counter | `reason` |
| `exec_duration_seconds` | histogram | `template` |
| `execs_total` | counter | `result` (ok, nonzero, timeout, cancelled, error) |
| `pool_available` | gauge | `template` |
| `egress_requests_total` | counter | `decision` |
| `api_requests_total` | counter | `route`, `code` |
| `api_request_seconds` | histogram | `route` |
| `reconcile_orphans_total` | counter | `kind` (container, volume, network) |
| `ui_sessions_active` | gauge | — |
| `event_subscribers` | gauge | `stream` (events, exec_output) |

A Grafana dashboard JSON lives in `deploy/grafana/` and is provisioned by the Compose setup.

## 16. Success metrics

| Area | Metric |
|---|---|
| Security | 100% of escape suite passing in CI on gVisor for every merged PR |
| Performance | Published benchmark results versus §8.2 targets, including misses with explanation |
| Usability | Fresh Ubuntu 24.04 VM to first successful exec in ≤ 10 minutes following the README |
| Diagnostics | `doctor` identifies every missing prerequisite in the install test matrix |
| Agent demo | Reference agent pass rate reported per model on the 10-fixture set; parallel mode shows improvement over single attempt |
| Showcase | README with recording, dashboard shown in the demo video, docs site, benchmark page, at least three technical blog posts |
| Verification | Zero false passes on a seeded corpus of bad patches (test deletion, test weakening, policy edits, forged reports, early exit, secret leak) on every merged PR, from v0.5 |
| Standalone gate | A CI example that runs `arcana gate` on a pull request with only Docker and runsc, and reports its median run time on two reference repositories (one Go, one TypeScript) |
| Guardrails | Every policy rule has a named enforcer and a test; a run with an unenforceable rule is refused, from v0.6 |
| Invariants | INV-1 to INV-7 `met` and INV-9, INV-10, INV-11, INV-15 `met` by v0.5; INV-8, INV-12, INV-13, INV-14 `met` by v0.6; every `met` has its named check passing in CI |

## 17. Risks and open questions

| # | Risk / question | Mitigation / plan |
|---|---|---|
| R1 | gVisor's rootfs overlay may hide in-sandbox writes from Docker (`docker cp`, `docker commit`) | Design avoids both: files and snapshots go through exec; verify byte-identical exec read/archive round trips in spike T0.4 |
| R2 | Docker exec cannot signal processes | `sbx-exec` helper (§9.4); verify under runsc and runc in spike T0.3 |
| R3 | Volume disk quotas not portable | Watchdog plus optional tmpfs backend; documented as soft limit |
| R4 | Docker network address pool exhaustion | Own subnet allocator with small prefixes (FR-NW-5) |
| R5 | Bind-mounting a host binary into gVisor sandboxes may behave differently | Verify in spike T0.3; fallback: copy helper into the sandbox at create via exec + tar |
| R6 | Warm pool sandboxes cannot change network mode after start | Pool keyed by template and network mode; incompatible requests cold-start |
| R7 | GitHub Actions runners' support for runsc or KVM may change | CI installs runsc each run; Firecracker tests optional and skipped when `/dev/kvm` is absent |
| R8 | Codespaces may not support runsc | Best effort with clear fallback messaging |
| R9 | Embedding the frontend could make `go build` depend on Node | Dashboard optional at build time with a placeholder page (FR-WD-10); release builds include it |
| Q1 | Final project name | Resolved 2026-10-13: **Arcana** |
| Q2 | Need for scoped keys (read-only, per-template)? | Defer; revisit after v0.3 feedback |
| Q3 | Remote snapshot storage (S3-compatible) | Out of scope for v0.3; interface left open |
| R10 | A credential inside the agent sandbox can be stolen by a prompt-injected agent | Prefer an API key kept outside the sandbox; egress allowlist; never push credentials in the sandbox (INV-13); see Q4 |
| R11 | The gate cannot fully stop a deliberately malicious patch | Document it; base-commit rules, evidence checks, network `none`; seeded adversarial corpus in CI (INV-15) |
| R12 | Install scripts and dependencies are hostile code | Separate install step, registry allowlist, then network `none` (FR-GT-6) |
| R13 | Flaky tests make the evidence rule fail good patches, or hide a regression | The base suite runs once, tests failing there are excluded and listed, no automatic retries, and a known-flaky list may live in the policy (Q7 resolved) |
| R14 | Agent CLIs change flags, output or terms without notice | Adapter interface declares its contract; adapter tests against the real CLI; terms review before each new adapter |
| R15 | The new sandbox sweep removes a live resource | Ownership rules in INV-4, a Quint model, and tests with real Docker |
| R16 | Frozen areas rot while new work proceeds | Bug and security fixes stay allowed; generated code is still regenerated; CI keeps running their tests |
| Q4 | Local model gateway through `ANTHROPIC_BASE_URL` so an API key never enters the sandbox | Open until v0.6; not decided. TLS interception is forbidden, so the egress proxy cannot inject a key |
| Q5 | Can a subscription sign-in persist between runs without Arcana storing it, and do the provider's terms allow it? | Open until v0.6. The PRD promises no persistence |
| Q6 | Lockfiles and package manifests a patch changes | Resolved 2026-12-15: they are inputs, not judge files. Install from the patch's lockfile in frozen mode, from allowlisted registries only, cap the verdict at `needs-human` and list the dependency changes (INV-11, FR-GT-6) |
| Q7 | Tests that fail or flake on the base commit | Resolved 2026-12-15: run the base suite once, exclude failing tests from the evidence and list them, no automatic retries, optional known-flaky list in the policy (FR-GT-8, FR-PL-9) |
| Q8 | Where attempt history lives for a gate in an ephemeral CI runner | Resolved 2026-12-15 for v0.5: an optional history file from the caller. Without it a `pass` is allowed and the verdict records `history: unavailable`. An explicit empty history is valid, and unreadable or malformed history is `Halted` (`history_invalid`). A policy option can require history (`history_required`, checked in preflight) (FR-GT-9, FR-PL-10) |
| Q9 | Policy file name and test report formats | Resolved 2026-12-15: `.arcana/policy.yaml`; `go test -json` for Go and JUnit XML for TypeScript (FR-PL-1, FR-GT-12) |
| Q10 | Where the Quint and Bend specifications live | Resolved 2026-12-15: top-level `specs/quint/` and `specs/bend/`, recorded in the Decision log |
| Q11 | A policy with zero required checks, no policy, or an invalid policy | Resolved 2026-12-15: `needs-human` with `no_required_checks`; `needs-human` with `no_policy`; `Halted` with a configuration error (INV-10) |

## 18. Glossary

| Term | Meaning |
|---|---|
| Sandbox | An isolated, ephemeral environment (one container or microVM) owned by an API key |
| Template | Named image plus defaults used to create sandboxes |
| Warm pool | Pre-started sandboxes waiting to be handed out |
| Exec | One command run inside a sandbox |
| Snapshot | Saved copy of a sandbox's `/workspace` plus its creation spec |
| Fork | Creating several sandboxes from one snapshot |
| runsc | gVisor's OCI runtime |
| Egress proxy | The component that enforces the outbound allowlist |
| envd | The in-sandbox gRPC daemon (stretch) that lets a host run commands and move files in a sandbox without Docker exec |
| Reconciliation | Matching real Docker objects to database state at startup and removing orphans |
| Dashboard | The React web UI served at `/ui` (read-only in v0.3; sandbox, snapshot and key management from T4.4) |
| Session | A browser login for the dashboard, created from an API key and carried in a cookie |
| Run | One agent working on one task in a sandbox, then verification and optional publishing (§7.15) |
| Policy | The repository file, read from the base commit, that states allowed hosts, protected paths, limits, required checks and approvals (§7.16) |
| Gate | The check of a patch in a fresh sandbox that returns a verdict; it can run alone (§7.17) |
| Verdict | The gate's result: `pass`, `fail` or `needs-human` |
| Base commit | The commit a patch applies to. Policy, rules and original tests come from it |
| Attempt | One gate execution for a base commit and patch hash. All attempts are kept |
| Approval | A human decision, with a separate permission, that lets a `needs-human` patch go out |
| Publisher | The separate sandbox that holds push credentials and pushes a verified commit to a new branch |
| Adapter | The part that runs one agent's official CLI for a run and declares what it can enforce |
| Judge file | A file that decides the verdict: the policy, original tests, test and build config, scripts and CI files. Taken from the base commit, and a patch that changes one is at least `needs-human` (INV-11) |
| Input | A file the checks consume but that does not judge them, such as a lockfile or dependency list. Installed from the patch in frozen mode; a change caps the verdict at `needs-human` |
| Gate run | One execution of the gate, with its own run ID recorded on its resources and a liveness check, so cleanup never removes an active run (INV-4) |

## 19. Invariants

An invariant is a rule that must hold in every state and every interleaving, so it is checked by a model or a test and not by review. IDs are never reused. Each entry gives the rule in plain words, the reason, the scope, the status today, and how it will be checked.

**Rules come first, not the code.** Where the code differs from a rule, the entry says so. Statuses:

- **met**: the code satisfies the rule and a check exists.
- **not met**: the code is known to differ from the rule.
- **unclear**: the code may satisfy the rule, but nothing proves it or the evidence is partial.
- **not built**: the feature the rule protects does not exist yet.

Check methods:

- **Quint** models ordering and concurrency (interleavings of reaper, admission, approval, sweep).
- **Bend** models pure decisions (a function from inputs to a decision) together with conformance tests that run the real function against the model's cases.
- **Tests** run against real Docker, gVisor and git.

Quint and Bend are used only for Arcana's own specifications, never for users' repositories (§3.2). The specifications live in the top-level directories `specs/quint/` and `specs/bend/` (Q10, ADR 0011); neither exists yet.

### Sandbox invariants (exist today)

**INV-1. A finished sandbox never comes back.**

- **Rule.** A sandbox that is `destroyed`, `failed` or `expired` never becomes `creating`, `running` or `destroying` again.
- **Why.** A revived sandbox would run work in a state nobody tracks or limits.
- **Scope.** Sandbox lifecycle in the orchestrator and store, for all drivers.
- **Status.** unclear. The pure `Step` function ignores every event in a finished state, and the store update is a compare-and-set on the previous state. Nothing at the database level forbids another write from changing a finished row.
- **Check.** Bend for the full transition table. Quint for concurrent destroy, reaper and reconcile. Tests with a real restart.

**INV-2. Nothing is admitted after destroy is requested.**

- **Rule.** Once destroy is requested for a sandbox, no new exec, file, archive or snapshot operation is admitted. Work admitted earlier may be interrupted, but it is never reported as a success if its result is interrupted or uncertain (INV-5).
- **Why.** Late work races with cleanup and can leave an unproven command running or report a result from a half-destroyed sandbox.
- **Scope.** Exec, streaming exec, files, archives, snapshots and the workspace watchdog.
- **Status.** met. Every path, the watchdog included, is admitted by the statement that inserts its `execs` row, which inserts nothing unless the sandbox is `running` in the same write. Proven by `TestAudit_V1_INV2_WatchdogAdmittedAfterDestroy` (watchdog scan) and `TestAudit_V1_INV2_DestroyBetweenActivityAndCreateExec` (user command and file transfer, the path that archives and snapshots also use).
- **Check.** Quint for admission against destroy ordering. Tests with a real Docker destroy during an exec, a file transfer and a watchdog scan.

**INV-3. An expired sandbox is destroyed on time.**

- **Rule.** After a sandbox's TTL or idle deadline passes, Arcana records the destroy request within 5 seconds, and the runtime resources are gone within 60 seconds. The 60 seconds assumes a responsive Docker. If Docker does not respond, Arcana keeps retrying and reports itself unhealthy. Recording the destroy request never waits for Docker. Several hung sandboxes cannot starve the others. A sandbox is never destroyed as idle while a user command or file transfer is running in it, or after activity that was recorded before the destroy request (FR-LC-5). A command or transfer record that never closes can hold off idle expiry only until the TTL.
- **Why.** TTL is a promise about cost and exposure. A hung runtime call for one sandbox must not keep all the others alive.
- **Scope.** The reaper and its destroy path. Worker counts and per-call timeouts are design details and are not part of this PRD.
- **Status.** met. Each reaper pass records every due destroy before it starts any, and never waits for the runtime. Every sandbox has its own destroy attempt, shared by all callers, with a timeout and retries, so a hung one holds up nobody else. While destroys keep failing, the `arcana_healthy` metric is 0 and the log says so; `/v1/health` stays a pure liveness check. The idle part is decided and recorded by one statement. Proven with fault injection by `TestAudit_V2_INV3_HungDestroyStarvesOtherExpiredSandboxes`, `TestReap_RecordsAllDueDestroysBeforeCallingTheRuntime`, `TestDestroy_TimedOutCallIsRetriedAndHealthRecovers`, `TestDestroy_CallIgnoringCancellationKeepsItsSlot` and the V3 tests, and with a real server and real sandboxes by `TestServer_DockerStopsAnswering`: one delete that hangs, then a Docker that does not answer for 75 seconds.
- **Check.** Quint for fairness and starvation (one hung destroy, many expired). Tests with fault injection on the fake driver, and a proxy in front of the real Docker that stops answering.

**INV-4. No managed resource stays without an owner.**

- **Rule.** Assuming a responsive Docker (as in INV-3), no managed container, volume, network or egress proxy stays without an owner for more than 5 minutes, at startup and while the server runs. The 5 minutes start when ownership ends. These count as owners:
  - a sandbox row in `running` or `destroying`;
  - a create (its `creating` row, an in-flight create or a pool fill), until the create deadline of 2 minutes. The deadline covers the whole create, including waiting for the driver's create gate. When it passes, Arcana cancels the create, fails the row with reason `create_timeout` and starts cleanup. The create keeps its ownership until it has actually stopped, so the sweep never races a live create. If a create cannot be stopped, ownership continues and Arcana reports itself unhealthy, as in INV-3. If image pulls are ever added, they happen before the create deadline starts;
  - an active warm-pool member;
  - a gate run that is still active. Each gate run has its own run ID, recorded on every resource it creates, and a liveness check. Cleanup never removes resources of a run that passes the liveness check.

  The sweep never removes an owned resource, and ownership is established by recorded facts, not by a grace period alone. A standalone gate uses its own installation ID. On its next run it removes only leftovers of runs that fail the liveness check.
- **Why.** Leaks hold memory, disk and subnets until an operator notices. A wrong removal destroys live work, which is worse. A deadline on creates keeps the protection from becoming a leak of its own. The deadline is generous on purpose: the Docker driver does not pull images (it only inspects the image and fails if it is missing), and the measured cold create maximum is about 1.2 seconds.
- **Scope.** Docker resources of one installation ID. The containerd and Firecracker drivers are frozen and receive bug fixes only.
- **Status.** met for the server on Docker; gate part not built. Every sandbox ID has an owner in memory from before its first resource until its row or its destroy takes over, and a create ends at its deadline of 2 minutes (`TestAudit_V4b_INV4_NoTwoMinuteCreateDeadline`, the `TestDeadline_*` tests). A sweep runs every minute, after a failed create and at startup. It reads memory and then the database again immediately before each delete, and deletes nothing if an owner is unclear (the `TestSweep_*` tests, some on real Docker with `runsc`, including a random stress test). If a pass stays incomplete for more than 4 minutes, Arcana reports itself unhealthy. A resource with unexpected labels is logged and stays until an operator removes it. The gate has no run ID or liveness check yet.
- **Check.** Quint for:
  - the ordering "an owner is recorded before its resource exists";
  - sweep against create and pool fill, including that ownership ends only after the create has stopped;
  - a create that outlives its deadline and one stuck on the create gate;
  - a live gate run against a dead one.

  Tests with real Docker: kill mid-create, leak a volume and a network, then run the sweep. Assert that leaks are removed, while live sandboxes, pool members, creates within their deadline and active gate runs are untouched. Also test a create that exceeds the deadline and confirm it is cancelled before cleanup starts.

**INV-5. An uncertain exec is never a success.**

- **Rule.** An exec whose result cannot be proven (helper failure, missing or invalid status, unconfirmed cleanup, deadline reached) is never reported as successful, and the sandbox is destroyed. This holds for every command and transfer that may have started. There are two exceptions, and in neither is a result reported as a success:
  1. **A command that provably never started.** If Docker gave no HTTP answer and the request that starts the command was never sent, the caller gets `503 runtime_unavailable`, the record closes without a result and the sandbox stays. If Docker answered with an error, or the start request may have been sent, the rule applies. A restore that never started still ends its new, empty sandbox.
  2. **Arcana's own disk check.** A check without a result is recorded as such and the sandbox stays. Failures count only while Docker answers (it lists containers within 5 seconds); a failure while Docker does not answer does not count and does not reset the count, and only a successful check does. A check that runs out of time gives the next check of that sandbox more time: 10 seconds at first, then 30, then 60. A timeout counts as a failure, but it ends the sandbox only at 60 seconds. When `du` reports errors, it is run again within the same limit, and a repeated scan that runs out of the time left is an ordinary failure, because the first scan already finished in time. Other failures end it at 3 in a row, timeouts included, so mixing the two ends a sandbox after 5 failures in a row at the latest. A successful check keeps its time limit, and after one that took more than 10 seconds the sandbox waits at least four times as long for its next check. The limits are kept in memory and start at 10 seconds after a restart; `limits.exec.max_timeout_seconds` does not shorten them. A sandbox ended this way gets the reason `disk_check_failed`, because the user ran no command. A check over the limit ends the sandbox at once with `disk_quota`, and a stopped or missing container ends it with the reason of the check (`exec_uncertain` or `exec_deadline`). A disk check that is open when Arcana starts again is closed and is not interrupted work.
- **Why.** A false success would feed a false `pass` to the gate. The exceptions exist because a short Docker outage destroyed idle sandboxes and their files. In the first, nothing ran, so nothing is uncertain. In the second, `du` only reads and nobody relies on its result. It still ends after repeated failures, because code in the sandbox can break a check and must not escape the disk limit that way. A large workspace takes long to measure, and v0.3.0 never ended a sandbox because its check timed out, so a timeout first buys more time.
- **Scope.** Sync and streaming exec, and everything built on them (files, snapshots, gate checks). Only the Docker driver can prove that a command never started; with the others the rule applies.
- **Status.** met. `execStep` maps a helper failure to `exec_uncertain` and a hard deadline to `exec_deadline`, each with a sandbox destroy, and a completion is accepted only when exit code, cleanup marker and transport status agree (§9.4). The exceptions are the input `neverStarted` of `execStep` (proof: `internal/runtime/docker/start.go`) and `checkStep`, whose Bend law `check_failures_end_within_five` proves that no mix of failures and timeouts keeps a sandbox alive. Tested with real Docker by the `TestOutage_*` tests, which include 30 random outages, and by `TestDiskCheck_BrokenByUserCode`.
- **Check.** Bend for the pure `execStep` and `checkStep` tables. Tests with real Docker that kill the helper, corrupt the status file and make Docker unreachable.

**INV-6. Keys stay apart.**

- **Rule.** A non-admin key never sees or affects another key's resources: sandboxes, snapshots, runs, approvals, events, output tails and sessions. The other key's resource looks absent (`404`).
- **Why.** Tenant isolation, and not leaking that a resource exists.
- **Scope.** Every route and stream.
- **Status.** unclear. Sandboxes are proven by ESC-21, and snapshots, events and tails are filtered by owner in code, but no escape test drives every route with two keys. Runs and approvals are not built.
- **Check.** Bend for the "who may see what" decision. Tests with two real keys against every route, with a check that fails when a new route has no wrong-owner test (AGENTS rule 7).

**INV-7. Egress reaches only allowlisted public hosts.**

- **Rule.** Sandbox egress reaches only allowlisted hostnames, on ports 80 and 443, at public addresses. The address is checked after DNS resolution, and the checked address is the one dialled. There is no unrestricted mode and no TLS interception.
- **Why.** It stops exfiltration, SSRF and cloud metadata theft, and it limits what a prompt-injected agent can reach.
- **Scope.** The egress proxy (Docker driver). The install step of the gate uses the same proxy.
- **Status.** met for the Docker driver. `netpolicy.Public` rejects private, loopback, link-local, carrier-grade NAT, documentation, mapped and tunnelled ranges, and ESC-15 to ESC-19 drive the attacks. The containerd path has been verified only on a nested containerd, and it is frozen.
- **Check.** Bend and a property test for `Public` over the address space. Tests ESC-15 to ESC-19 with real Docker and gVisor.

### Verification invariants (not built)

**INV-8. Only verified patches get out.**

- **Rule.** A patch is published only with a `pass`, or with a `needs-human` that a human approved. Both are bound to the exact base commit and patch hash. A `fail` can never be approved. Approving needs a separate approve permission, approval is never exposed through MCP, and the credential that started a run cannot approve it.
- **Why.** This is the product promise. The agent, or whoever started it, must not be able to release its own work.
- **Scope.** Runs, approvals and publishing (v0.6). In v0.5 `needs-human` is only reported and nothing is published.
- **Status.** not built.
- **Check.** Quint for run state, approval and publish ordering. Bend for the publish decision from verdict, approval, hashes and permissions. Tests with real git: wrong commit refused, existing branch refused, force-push impossible, starter key refused.

**INV-9. Missing evidence is never a pass.**

- **Rule.**
  - Missing evidence never produces a `pass`.
  - Once patch code has started, a resource limit hit (memory, disk, PIDs or time), a dead sandbox or an uncertain exec is a `fail` with a reason. `Halted` (no verdict) is only for errors shown to be independent of the patch. If the cause is unclear, the result is `fail`.
  - A required check that times out or crashes is a `fail` with a reason.
  - A host that the policy denies is a `fail`. An unreachable allowed registry is `Halted`.
  - A `fail` that is already recorded stays a `fail`, even if a later error stops the run.
  - Every attempt for the same base commit and patch hash is kept. When attempt history is available (Q8), a `pass` that follows an earlier `fail` for the same pair is reported as `needs-human`. Without history the rule cannot apply, and the verdict records `history: unavailable`. An explicit empty history is valid (a first run). History that a policy requires but the caller did not supply is `Halted` with reason `history_required`, and history that is unreadable or malformed is `Halted` with reason `history_invalid`. Both are checked in preflight, before any patch code runs.
- **Why.** The gate must fail closed, and an agent must not be able to turn a failure into a "system error" that gets retried until it passes. Keeping attempts stops a flaky retry from laundering a failing patch.
- **Scope.** The gate (v0.5) and runs (v0.6). Patch code has started at the first step that runs content from the patch, which includes install scripts. Errors before that point (for example Docker failing while the base commit is placed in the sandbox) are independent of the patch and are `Halted`.
- **Status.** not built.
- **Check.** Bend for the classification from phase and cause to `fail` or `Halted` (with `fail` as the default for an unclear cause), for the rule that a recorded `fail` is sticky, and for the attempt rule. Tests with fault injection: kill Docker or the proxy before patch code starts (`Halted`); exhaust memory, disk, PIDs and time, or kill the sandbox, after it starts (`fail`); deny a host (`fail`); take a registry down (`Halted`); supply no history, an empty history, and a malformed history, with and without a policy that requires history, and confirm that no patch code runs in the `Halted` cases and that the CLI exits non-zero.

**INV-10. The verdict is the worst result of the required checks.**

- **Rule.** The verdict is the worst result across the required checks defined in the base commit, with the order `fail` worse than `needs-human` worse than `pass`. A required check is a check named in the policy (build, lint, a test command), not an individual test, and individual tests follow INV-15. A missing, skipped or removed required check gives `fail`. A policy with zero required checks gives `needs-human` with reason `no_required_checks`. A base commit without a policy file gives `needs-human` with reason `no_policy`. An invalid policy is `Halted` with a configuration error. Adding a failing check never improves a verdict.
- **Why.** An agent must not improve its result by deleting or avoiding checks.
- **Scope.** The gate's verdict function.
- **Status.** not built.
- **Check.** A Bend proof that the verdict is the worst of an ordered set and so never improves when a check is added, plus conformance tests that run the real function on the model's cases, including the `no_policy` and `no_required_checks` cases.

**INV-11. The base commit judges.**

- **Rule.** Judge files come from the base commit, and the gate judges with those versions. Judge files are the policy, original tests, test and build config, scripts (`package.json` scripts, Makefiles) and CI files. A patch that edits a judge file is at least `needs-human`. "Edits" includes adding, renaming and deleting, for example adding a new test config. Inputs are different: lockfiles and dependency lists are not judge files. They are installed from the patch in frozen mode, from allowlisted registries only, the verdict is capped at `needs-human`, and the report lists the dependency changes.
- **Why.** The patch is the thing being judged and must not be able to change the judge. A new dependency is a legitimate change that cannot build against the base lockfile, but it is also a supply-chain risk, so a human sees it.
- **Scope.** The gate and run preparation. A file such as `package.json` is split by field: scripts are judge material and dependency fields are inputs.
- **Status.** not built.
- **Check.** Bend for the classification of a changed path as judge file, input or other, including add, rename and delete, and for the verdict cap. Tests (ESC-29) with a patch for each kind of change.

**INV-12. A late approval does nothing.**

- **Rule.** An approval after `Halted`, `Rejected` or `Passed`, a repeated approval, and an approval for another base commit, attempt or patch hash have no effect.
- **Why.** Late, replayed or mismatched approvals could release something that was never approved.
- **Scope.** Runs (v0.6).
- **Status.** not built.
- **Check.** Quint for run state against approval ordering. Bend for the approval decision. Tests for replay and race with a stop.

**INV-13. The agent never holds push credentials.**

- **Rule.** No push credential is in the agent sandbox, its environment, its mounts or the files it can read. Only the separate publisher holds push credentials.
- **Why.** The agent is the target of prompt injection. A credential it holds is a credential it can leak or use.
- **Scope.** Agent sandbox and publisher (v0.6). Model credentials are a different risk (FR-RN-5, §12.5).
- **Status.** not built.
- **Check.** Tests with real Docker (ESC-31) that inspect the agent sandbox and its network reach.

**INV-14. An unenforceable rule stops the run.**

- **Rule.** If the runtime, the proxy or the agent adapter cannot enforce a rule in the policy, the run does not start, and the refusal names the rule. This includes limits an adapter cannot enforce itself.
- **Why.** A rule that is written down but not enforced is worse than no rule.
- **Scope.** Run preflight (v0.6), and the gate for the rules it depends on (v0.5). Docker with runsc is the supported runtime.
- **Status.** not built.
- **Check.** Bend for the table from rule kind to enforcer, which must be total. Tests with a policy that uses an unsupported rule and with an adapter that lacks a turn limit.

**INV-15. Exit code 0 is not evidence.**

- **Rule.**
  - An exit code of 0 alone is never evidence of success.
  - Original tests in files the patch did not touch must be shown to have run and passed with the patch. A missing or failing test is a `fail`.
  - Original tests that the patch edited, renamed or deleted give `needs-human`. The gate also runs the base version of such a test where it compiles, and shows both results. A failing base version of a touched test is not by itself a `fail`.
  - A base version that no longer compiles must not hide the results of untouched tests in the same package.
  - If no original test passed on the base commit, the verdict is at most `needs-human`, with reason `no_base_evidence`.
  - The base suite runs once. Tests that fail there are excluded from the evidence and listed in the report. There are no automatic retries. A known-flaky list in the policy of the base commit is honoured.
- **Why.** A patch can delete tests, skip them, or exit early with 0. At the same time a legitimate change often edits tests, which needs a human and not an automatic `fail`.
- **Scope.** The gate (v0.5). The limitation: patch code runs in the same sandbox as the tests, so a deliberately malicious patch can try to forge reports or tamper with the runner. The gate lowers this risk with base-commit rules and network `none`, and cannot fully stop it.
- **Status.** not built.
- **Check.** Bend for the per-test classification (untouched, touched, deleted, failing on base) and the verdict bound it implies. Tests (ESC-30) with adversarial fixtures that delete tests, skip them, forge a report, exit early, edit a test, and break the compilation of a touched test next to untouched ones.

### Summary

| ID | Status today | Target release | Main check |
|---|---|---|---|
| INV-1 | unclear | v0.5 | Bend, Quint, tests |
| INV-2 | met | v0.5 (keep) | Quint, tests (`TestAudit_V1_INV2_WatchdogAdmittedAfterDestroy`, `TestAudit_V1_INV2_DestroyBetweenActivityAndCreateExec`) |
| INV-3 | met | v0.5 (keep) | Quint, tests (`TestServer_DockerStopsAnswering`) |
| INV-4 | met for the server on Docker; gate part not built | v0.5 | Quint, tests |
| INV-5 | met | v0.5 (keep) | Bend, tests |
| INV-6 | unclear | v0.5 (runs: v0.6) | Bend, tests |
| INV-7 | met | v0.5 (keep) | Bend, tests |
| INV-8 | not built | v0.6 | Quint, Bend, tests |
| INV-9 | not built | v0.5 | Bend, tests |
| INV-10 | not built | v0.5 | Bend proof, conformance tests |
| INV-11 | not built | v0.5 | Bend, tests |
| INV-12 | not built | v0.6 | Quint, Bend, tests |
| INV-13 | not built | v0.6 | Tests |
| INV-14 | not built | v0.5 (gate), v0.6 (runs) | Bend, tests |
| INV-15 | not built | v0.5 | Bend, tests |
