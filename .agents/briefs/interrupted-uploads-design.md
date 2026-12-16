# Interrupted uploads: design

Status: approved on 2026-12-16 with changes, and implemented. This text includes the changes: archives without a tar end marker are accepted as before (separate issue), and `unpack` passes the archive to `/bin/tar` unopened.

## 1. What happens today

Reproduced over the HTTP API on Docker + runsc (`test/integration/upload_interrupted_test.go`), with a 16 byte file in place and a client that stops after 600,000 bytes:

| Case | Old file replaced by the partial one |
|---|---|
| Content-Length, client disconnects | 5 of 5 |
| Content-Length, client closes only its sending side | 5 of 5 |
| Chunked, client disconnects | 5 of 5 |
| Chunked, client closes only its sending side | 5 of 5 |

When the client was still listening it got a 500, so the failure was reported, but the old file was already gone.

Causes:

1. `transfer` (`internal/orchestrator/exec.go`) drops the read error and closes stdin.
2. `writeSandboxFile` (`internal/sbxexec/files_linux.go`) takes end of input as "complete" and renames.
3. `envd` sends SIGTERM and then closes stdin. The writer can see end of input first. This is the CI failure that leaves `new` or `partial`.
4. The writer creates its temporary file before it listens for SIGTERM. A signal in between kills it and leaves the file. This is the CI failure that leaves `.arcana-write-*`.

If Arcana itself dies during an upload, cause 2 applies as well: stdin closes and the partial file is saved.

Archives:

| Upload | Result today |
|---|---|
| Cut inside the gzip data | Reported as failed |
| Complete archive, then fewer bytes than announced | Reported as failed |
| Fully sent, but the gzip data ends cleanly before the tar end marker | **Reported as success**, files missing |

The first two rely on the host noticing the read error. The helper never knows.

## 2. Rule

The writer commits only after an end marker that states the total size, and only if it matches what it received. Anything else, including plain end of input, means "discard". No signal and no timing is involved in that decision.

## 3. Framed input

| Part | Format |
|---|---|
| Data frame | 4 byte big-endian length, 1 to 65536, then that many bytes |
| End marker | 4 zero bytes, then the total size as 8 bytes |

- After the end marker the input must end. An extra byte, an oversized frame, a wrong total or a missing marker is an error: exit code `FileIncomplete` (15).
- The host sends the end marker only after the request body ended cleanly. Go's HTTP server reports a short Content-Length body and a chunked body without its last chunk as errors, so neither gets a marker.
- The frames are ordinary stdin bytes, so Docker, containerd and Firecracker need no driver change.
- An empty file is just the end marker. A file exactly at the limit gets its marker; one byte more gets none and returns 413 as today.

## 4. Helper commands

Two new commands replace `write` and the direct `/bin/tar -xzf` call.

**`put`** writes one file:

1. Listen for SIGTERM, then create the temporary file.
2. Copy the frames, check the end marker and the size, sync, rename.
3. Print the size. The host compares it with what it sent before it reports success.

Creating, removing and renaming the temporary file share one lock with the SIGTERM handler, so a signal leaves either the old file or the complete new one, and no temporary file. The signal only makes cleanup faster.

**`unpack`** extracts an archive:

1. Read the frames and pass their content to the image's `/bin/tar`, with the same options as today.
2. Succeed only if the end marker was valid and tar succeeded. A missing marker is a failure even if tar succeeded.

Snapshot restore uses `unpack` too. It keeps its checksum check, and existing snapshots still restore. The host still never opens an archive.

`write` is removed from the new helper, so nothing can commit without an end marker.

## 5. Host

- For file transfers, `transfer` returns the read error instead of dropping it. Ordinary commands keep today's behaviour, because they may exit without reading stdin.
- Success, the audit event and 204 need all of: end marker sent, helper finished with 0, sizes equal.
- Nothing is sent after the request was cancelled, the limit was passed or the body failed. The size limit counts file content, not the frames.
- A complete upload whose client leaves after the end marker was sent may be saved. The path then holds the old or the new file, always a complete one. If the helper confirmed it, the audit event is recorded.

## 6. envd

`WriteFileRequest` gets a third message, `complete`, with the total size. Without it envd never sends the end marker, so closing the stream no longer commits.

On a broken stream envd closes the writer's stdin instead of signalling it. A writer that does not stop within 5 seconds is killed, as today.

The two failing tests stay exactly as they are. Other envd tests and `envdprobe` that expect a successful upload must now send `complete`. The helper tests that call `write` move to `put` with framed input. Their checks stay.

## 7. Sandboxes that still have the old helper

| Runtime | Old helper stays in |
|---|---|
| Docker, containerd | Sandboxes created before the upgrade. Checked on Docker: replacing the helper on the host does not change a running sandbox |
| Firecracker | The same, **and new sandboxes until the operator rebuilds the root filesystem image** with `scripts/build-rootfs.sh` |

An old helper does not know `put` or `unpack`. It exits with 125 before it reads any input, so the old file stays as it was. The new helper never uses 125 for these commands, so the host can tell the two cases apart.

Option A was approved. `arcana doctor` starts each Firecracker image and reports an old helper.

| Option | For | Against |
|---|---|---|
| **A. Refuse uploads with a clear error (recommended)** | Small, always safe | No uploads into those sandboxes until they are recreated (at most `max_ttl_seconds`, 24 hours by default) |
| B. Old `write` to a temporary name, then `mv` once the host knows it is complete | Uploads keep working | Needs `mv` in the image, extra commands per upload, leaves a temporary file if Arcana dies in between, and a second path to maintain |
| C. Keep using the old `write` | No work | Keeps the bug. Rejected |

Reading, listing, deleting and downloading keep working in all cases. For A the error is 409 with a new code, `sandbox_outdated`, and the message "create a new sandbox; for Firecracker, rebuild the root filesystem image first". That changes `api/openapi.yaml` and both SDKs.

After a downgrade, an old server asks the new helper for `write`. That is refused, so it fails safely too.

## 8. Limits that remain

- An interrupted archive upload is reported as failed, but files extracted before the cut stay, as today. Extracting only after the whole archive has arrived would need room for a second copy on the sandbox disk.
- If the writer is killed outright (out of memory, or by a process in the sandbox), the old file is safe but a temporary file can remain.
- A fully sent archive whose tar data stops early without the tar end marker is still reported as a success, because GNU tar accepts it. That is tracked in its own issue.

## 9. Tests

| Test | Must fail if |
|---|---|
| HTTP on Docker + runsc: the four cases in §1. Old file unchanged, no temporary file, no audit event | End of input commits |
| The same for archives, cut in transit | The end marker is not checked |
| Empty file, exactly at the limit, one byte over | Wrong limit or marker handling |
| Every cut position of a small framed upload, in the helper | Any cut commits |
| Wrong total, oversized frame, bytes after the marker | That check is removed |
| SIGTERM at each step: before create, during copy, before rename | The handler starts late, or the lock is removed |
| Runtime connection lost during an upload, as when the server dies | Commit relies on the host staying alive |
| Old helper: 409, old file unchanged, reads still work | Falls back to `write` |
| envd: stream closed without `complete` | Closing the stream commits |
| The two failing envd tests, unchanged, many times in a row | Causes 3 or 4 return |

The HTTP test runs on Docker. The helper tests cover the shared code, and the existing containerd and Firecracker suites get one interrupted upload each. If Firecracker cannot run here or in CI, I will say so.

No new dependency and no migration.
