# Operating Arcana

## What lives where

| Path | Contents |
|---|---|
| `/etc/arcana/config.yaml` | Configuration ([reference](configuration.md)) |
| `data_dir` (default `/var/lib/arcana`) | `arcana.db` (SQLite, WAL mode: keys, sandbox records, audit events), `admin.key` (bootstrap key file), the embedded exec helper |
| Docker | Sandbox containers, workspace volumes, per-sandbox networks and proxies, all labelled as installation-owned |

Keep `data_dir` mode `0700` and owned by the service user.

## Service control

```sh
sudo systemctl status arcana
sudo systemctl restart arcana        # healthy sandboxes survive by default
journalctl -u arcana -f
arcana doctor --config /etc/arcana/config.yaml
```

Restarting keeps healthy sandboxes unless `server.destroy_on_shutdown` is true.
Commands interrupted by a restart fail closed. Startup reconciliation removes
orphaned containers, volumes, networks and proxies that this installation owns.
Shutdown waits up to `server.shutdown_timeout_seconds`.

Startup waits at most 20 seconds for sandboxes that must be destroyed. A destroy
that takes longer continues in the background, and `arcana_healthy` is 0 until it
succeeds. With Docker, removing other leftovers at startup takes at most 20
seconds too; what is left is logged and removed while the server runs.

With Docker, creating a sandbox takes at most two minutes; then it ends as
`failed` with reason `create_timeout`.

### Cleanup while the server runs

With Docker, Arcana looks every minute, and after a create that failed, for
containers, proxies, networks and volumes of this installation that belong to no
sandbox, and removes them. Examples are a container that Docker finished after
its create was cancelled, or a volume that could not be removed at first. Each
removal is an audit event `reconcile.orphan` and counts in
`arcana_reconcile_orphans_total`.

Nothing is removed while Arcana cannot read its database, cannot list the
resources, or while `arcana doctor` is running. A resource with a missing or
unexpected `arcana.*` label is logged once as a warning and **never** removed;
look at it and remove it yourself. If leftovers cannot be removed for more than
four minutes, `arcana_healthy` is 0.

### One server per data directory

`arcana serve` locks `data_dir/serve.lock` until it ends. A second server on the
same `data_dir` stops with `another arcana serve is already using data_dir ...`.
The kernel releases the lock when the process ends, also after a crash, so never
delete the file. `arcana keys` and `arcana doctor` work while the server runs.

The lock cannot protect a **copy** of `data_dir`, and a network file system may
not support it between machines. Keep `data_dir` on a local disk.

`data_dir/doctor.lock` tells the server that `arcana doctor` is using a test
sandbox. The server creates it, and doctor may run as root or as the server's
user. On a new installation, start the server or run doctor **as the server's
user** first: whoever comes first owns the database, and a server that runs as a
normal user cannot open files that belong to root.

With Docker, `arcana doctor` is safe at any time, also while the server starts, once the
server has created that file: do not run it during the very first start. With
containerd or Firecracker do not run it while the server is starting: its check can
fail, because startup may remove the test sandbox. It is safe to run it again.

## API keys

```sh
arcana keys --help        # create, list and revoke keys against the local database
```

The first start writes a bootstrap admin key to `data_dir/admin.key` (mode
`0600`) and prints it once. Rotate it by creating a new admin key and revoking
the bootstrap key. Keys are stored hashed. Never put keys in command arguments
or log them.

## Logs

Structured logs go to stderr (`log.format` `json` or `text`, `log.level`). They
never contain API keys, exec output or file contents. Under systemd they are in
the journal. If you run the container with a log driver, remember the bootstrap
key is printed once at first start; the Compose stack disables the driver for
that reason.

## Metrics

Prometheus metrics are served on `server.metrics_listen` (default
`127.0.0.1:9090`) at `GET /metrics`, separate from the API listener and
unauthenticated, so keep it on loopback or a private network. Series are
prefixed `arcana_`: API request counts and latency, sandbox create latency and
destroy counts, exec counts and duration, egress decisions and reconcile
orphans. `arcana_healthy` is 0 while sandbox destroys keep failing or hanging,
while a create does not stop 30 seconds after it was given up, or when leftovers
could not be removed for more than four minutes. That usually means Docker is
stuck. It returns to 1 once they end: alert on it, but do not restart Arcana for it, because that does not repair Docker.
`GET /v1/health` is only a liveness check and stays 200. A Prometheus and Grafana stack with a provisioned dashboard is in
[`deploy/compose`](https://github.com/brendatamaar/arcana/blob/main/deploy/compose/README.md).

## Audit log

Metadata-only events (never bodies, output or credentials) are stored in SQLite
for `audit.retention_days` and queried with `GET /v1/audit` using an admin key.
See [audit](audit.md). Creation rate limiting is described in
[rate limits](rate-limits.md).

## Backups

Stop the service (or use SQLite's online backup) and copy `data_dir`:

```sh
sudo systemctl stop arcana
sudo tar -czf arcana-backup-$(date +%F).tar.gz -C /var/lib arcana
sudo systemctl start arcana
```

This preserves API keys, sandbox metadata, audit history and snapshot archives
(`data_dir/snapshots`). Sandbox contents live in Docker volumes and are
ephemeral by design; only snapshots outlive a sandbox. Restoring requires the
same `data_dir` path and a matching or newer Arcana version. A backup taken
while a snapshot is being written may contain a `.part` file; Arcana removes
those at startup.

### Restoring

Stop Arcana before you restore a backup, and never replace the database while it
runs. A restored database does not know anything that happened after the backup.
At the next start Arcana **deletes** sandboxes, workspaces and snapshots that were
created since then, because nothing records who owns them. If you replace the
database of a running server, that happens within a minute. API keys that were
revoked since then are valid again, so revoke them once more. If you need a
sandbox that is newer than the backup, download its files before you restore.

Never start a second server from a copy of `data_dir` on the same Docker Engine.
Both would treat each other's sandboxes as leftovers and delete them.

## Snapshots

A snapshot is a gzip tar of a sandbox's `/workspace`, streamed out through exec
and stored under `data_dir/snapshots/<id>.tar.gz` (directory `0700`, files
`0600`) with its size and SHA-256 in the database. It captures the workspace
only: not running processes, not files outside `/workspace`, and not environment
values (only the key names are recorded). The host never opens sandbox files and
never extracts an archive; a restore verifies the stored hash, then extracts
inside the new sandbox.

Limits (see [configuration](configuration.md)): `snapshots.max_per_key`,
`snapshots.max_total_bytes` (compressed bytes on disk) and `snapshots.max_fork`.
Each archive is also capped by `limits.files.max_archive_bytes`. Size
`data_dir`'s filesystem for `max_total_bytes`.

Quiesce writers before snapshotting: if the workspace changes while `tar` reads
it, the snapshot fails rather than recording an inconsistent archive. Creating a
snapshot and restoring one are ordinary supervised execs, so they are subject to
the exec timeout (`limits.exec.default_timeout_seconds`); very large workspaces
may need it raised. A restore that fails verification or extraction destroys the
new sandbox with reason `restore_failed`. After a crash, startup reconciliation
removes interrupted `.part` files and archives that have no database record.
Deleting a snapshot removes the archive first, then the record.

## Uploads

An upload replaces the file only after Arcana has received all of it and told the
sandbox so. If the client disconnects, sends fewer bytes than announced or exceeds
the limit before that, or if Arcana itself stops, the old file stays as it was and
the request is not recorded as a success.

- A client that disconnects at the very end, after Arcana has received everything,
  gets no answer. The path then holds either the old or the new file, always a
  complete one. Read it back or upload again.
- If the process saving the file is killed outright (out of memory, or by another
  process in the sandbox), a temporary file named `.arcana-write-*` can remain next
  to the target. It is safe to delete, and it disappears with the sandbox.
- An interrupted archive upload is always reported as failed, but files extracted
  before the interruption stay in the sandbox.

## Docker outages

**Stop Arcana before you restart Docker**, and set `live-restore` in Docker, because a
restart stops all containers otherwise and their sandboxes end as `lost`.

If Docker refuses connections or does not answer while the containers keep running:

- Idle sandboxes are kept. The disk check of Arcana fails and is repeated later; failures
  while Docker does not answer do not count.
- A command or file transfer that is requested now gets `503 runtime_unavailable`. It did
  not run, and the sandbox is kept, so you can repeat it.
- Only a command or file transfer that was running when Docker stopped answering can still
  end its sandbox (`exec_uncertain`, `exec_deadline`): nobody can prove how it ended.

## Upgrades

Back up, replace the binary or package, then `systemctl restart arcana`. Read
the CHANGELOG first. Run `arcana doctor` afterwards. See [install](install.md).

**Pull the new proxy image before you restart.** A start replaces the egress proxy
of every running sandbox with network mode `allowlist`, using the image in
`network.proxy_image`. Arcana does not pull it. If you change that setting, or
your Docker removed the old image, run `docker pull <image>` (or build it) first:

- Image missing in Docker: the server refuses to start and changes nothing. Pull
  the image and start again. `arcana doctor` also reports it.
- No proxy can be started: the server refuses to start and names the sandboxes.
  None of them ends, but they have no network until a start succeeds.
- Docker stops answering while the proxies restart: the server refuses to start
  with `Docker stopped answering`. None of the sandboxes ends, but some have no
  network until a start succeeds. Check Docker and start again.
- Only some proxies fail, also at a second try, while Docker answers: those
  sandboxes end with reason `lost`, and the server starts.

Sandboxes keep the helper they were created with. When an upgrade changes how
uploads work, as 0.4.0 does, uploading into an older sandbox is
refused with `409 sandbox_outdated`. No file in it changes, but a refused archive
upload can leave its target directory behind, empty, if it did not exist before.
Commands, reads, listings, deletes and downloads keep working. Create a new sandbox to upload again.

With the Firecracker driver the helper is part of the root filesystem image, so
new sandboxes refuse uploads too until you rebuild every image with
`scripts/build-rootfs.sh`. `arcana doctor` starts each configured image and reports
one that is too old. Docker and containerd need no image change.

## Capacity

`limits.max_sandboxes` and the per-sandbox maximums bound host usage; size them
to the host's RAM, CPU and disk. Each allowlist sandbox adds a proxy container
(256 MiB, 0.5 CPU). With `workspace.backend: tmpfs`, workspace data consumes RAM.
