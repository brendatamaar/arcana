# Brief: bugs V3, V2 and V4

Fix bugs V3, V2 and V4 from docs/audit-quint-bend.md, in that order. You are the orchestrator. Follow .agents/skills/phase-routing/SKILL.md and .agents/playbook/routing.md.

## Before starting

1. Confirm the V1 fix is merged and main is green. If not, stop.
2. Call orchestrator_capabilities once. If it or delegate_task is unavailable, stop and tell me. Do not do everything alone.
3. Read AGENTS.md, docs/AGENTS.md, docs/PRD.md (INV-1 to INV-7, FR-LC-5) and docs/audit-quint-bend.md.
4. Save this prompt as .agents/briefs/bugs-v2-v4.md and commit it on the first branch. Every delegate must read it first.

## Who does what

- You write all the code, one fix at a time. These fixes share maintenance.go, lifecycle.go and store.sql, so never code two at once.
- Delegate only these, with at most 2 running at a time:

  a. V4 design draft, read-only, while you work on V3. Use the "Planning" row.
  b. Cross-review of every fix, read-only, by a different model family than the author. Use the "Review silang" row.
- Set the model options explicitly in target.options, and ask each delegate to report the model it actually used.
- Each brief states the goal, files, limits, what to check, and a report of at most 15 lines.
- Treat delegate results as claims. Check them yourself.
- Only you run the heavy test suites, one at a time, with TMPDIR=/tmp and GOFLAGS=-p=1. The VPS is small.

## V3: active sandboxes destroyed as idle

- Add an explicit exec kind (user, file, watchdog) in a new migration. Do not edit old migrations or reuse `internal`. Test upgrading a database that already has data.
- For the idle reason only, one SQL statement moves the sandbox to `destroying` if its last activity is old enough AND it has no unfinished user command or file transfer. Snapshot transfers count as file transfers; the watchdog does not count.
- If that statement changes nothing, skip quietly: no error, event or audit entry.
- TTL, user requests and exec limits work as before. A stuck exec row can never extend a sandbox past its TTL.
- Update FR-LC-5 and INV-3 in the PRD.

## V2: one stuck destroy blocks the others

- Record all due destroys first, without waiting for Docker.
- Then at most one Docker destroy in flight per sandbox, total bounded by limits.max_sandboxes, with no shared queue.
- Every caller uses the same path: API, reaper, exec cleanup, disk quota, failed restore and shutdown. A second caller joins the destroy already in flight. If a caller gives up waiting, the destroy continues.
- Each Docker call has a timeout and is retried. A call that ignores cancellation keeps its slot, so goroutines cannot pile up.
- Report unhealthy while destroys keep failing, and healthy after recovery. Do not expose sandbox IDs. Check the Helm probes and Compose health checks first: a stuck Docker must not put Arcana in a restart loop.
- Adjust the V2 test: wait, with a limit, for the responsive sandbox to be gone, and move the test clock past the timeout before expecting unhealthy. Keep every final condition.

## V4: leaked resources and no create limit. DESIGN ONLY, then STOP

After V2 is merged, update the delegate's draft to match the real V2 code, have it cross-reviewed, and show me:

- The 2 minute create deadline, covering the whole create including the wait for the create gate, and what happens when Docker ignores cancellation.
- How ownership is registered before any resource exists: cold create, pool fill, pool handover.
- The sweep: list, check owner, check again just before delete. If ownership cannot be determined, delete nothing.
- What happens after a crash, a lost Docker reply, a failed delete and a stuck `creating` row.
- How it works with V2's destroys in flight and with startup reconciliation.
- A table of every way the sweep could delete something in use, and what prevents it.
- The planned tests. Docker driver only; containerd and Firecracker behavior does not change.

Do not write V4 code until I approve. After that, open the V4 PR but do not merge it yourself.

## Every fix

1. Show the audit test failing before and passing after. Remove its `audit` tag so make check runs it.
2. In a temporary copy, remove the new mechanism and confirm the tests fail.
3. Run make check, make test-integration and make test-escape with ARCANA_REQUIRE_RUNSC=1.
4. Update the Quint model if the real design differs, the fix status in docs/audit-quint-bend.md, and docs/DECISIONS.md.
5. Open one PR per fix and get the cross-review.

You may merge V3 and V2 yourself only if every CI job is green, the cross-review has no open problems, and no existing test was weakened, skipped or deleted.

## Stop and ask me if

- A fix needs a PRD change beyond FR-LC-5 and INV-3, or a new dependency.
- A security rule or test would have to be loosened.
- The same check fails 3 times, or the reviewer still objects after 2 rounds.
- A bug turns out to be different from what the audit describes.

When you stop, show me: PR links, CI results, reviewer findings and how each was resolved, models used, and the V4 design.

## Also in the V3 PR

- In docs/audit-quint-bend.md, mark V1 as fixed in PR #4.
- In docs/PRD.md, change the INV-2 status to "met", in both the rule and the summary table, and name the tests that prove it.
