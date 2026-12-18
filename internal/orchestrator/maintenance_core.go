package orchestrator

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

type expirySnapshot struct {
	phase             Phase
	expires, activity time.Time
	idleSeconds       int64
}

// expiryReason gives absolute TTL precedence over idle expiry.
func expiryReason(now time.Time, value expirySnapshot) string {
	if value.phase != Running {
		return ""
	}
	if !now.Before(value.expires) {
		return "ttl"
	}
	if value.idleSeconds > 0 && !now.Before(value.activity.Add(time.Duration(value.idleSeconds)*time.Second)) {
		return "idle"
	}
	return ""
}

type reconcileAction uint8

const (
	keepInstance reconcileAction = iota
	removeOrphan
	markLost
	resumeDestroy
	removeInterrupted
)

func reconcileDecision(phase Phase, present, interrupted bool) reconcileAction {
	if terminal(phase) {
		return removeOrphan
	}
	if phase == Destroying {
		return resumeDestroy
	}
	if phase == Creating || !present {
		return markLost
	}
	if interrupted {
		return removeInterrupted
	}
	return keepInstance
}

// endEvent is the last transition of a sandbox whose destroy was recorded with this reason.
func endEvent(reason string) Event {
	switch reason {
	case "ttl", "idle":
		return ExpiredInstance
	case "lost":
		return LostInstance
	}
	return DestroyedInstance
}

// proxyDecision interprets the restart of all egress proxies at startup. A few failures end those
// sandboxes. If every restart failed, the cause is probably shared, so it must not end any.
func proxyDecision(tried int, failed map[string]error) (lost []string, err error) {
	lost = slices.Sorted(maps.Keys(failed))
	if len(lost) == 0 || len(lost) < tried {
		return lost, nil
	}
	details := make([]string, 0, len(lost))
	for _, id := range lost {
		details = append(details, fmt.Sprintf("%s: %v", id, failed[id]))
	}
	return nil, fmt.Errorf("no egress proxy could be restarted, so no sandbox was ended (%s)", strings.Join(details, "; "))
}

// maxCheckFailures is how many disk checks in a row may fail before the sandbox ends. Code in the sandbox
// can break a check, so it must not be able to break all of them.
const maxCheckFailures = 3

// checkLimits are the time limits of one disk check of a sandbox, in seconds. Its first check gets the
// first. Each timeout moves it to the next, and only a timeout at the last ends the sandbox: a large
// workspace takes long to measure, and v0.3.0 never ended a sandbox because its check timed out. The
// limit never goes down again, and it starts at the first after a restart.
var checkLimits = [...]int64{10, 30, 60}

// diskCheck is what the watchdog remembers about the checks of one sandbox.
type diskCheck struct {
	failures int // checks in a row without a usable result
	limit    int // index in checkLimits
}

// checkResult is how one disk check of a sandbox ended.
type checkResult int

const (
	checkUnder    checkResult = iota // the workspace is within its limit
	checkOver                        // it is over the limit
	checkFailed                      // no usable result, although the runtime answers and the sandbox runs
	checkTimedOut                    // like checkFailed, because the check ran out of time
	checkNoAnswer                    // no usable result, and the runtime does not answer
	checkGone                        // no usable result, because the instance is stopped or missing
	checkSkipped                     // no check ran
)

// checkStep returns the state after this check and the reason to end the sandbox, if any. gone is the
// reason if the instance is stopped or missing. Only a successful check resets the failures. Timeouts
// count as failures too, so mixing them with other failures cannot keep a sandbox alive: at most two
// timeouts can happen below the last limit, so the fifth failure in a row ends it at the latest.
func checkStep(prev diskCheck, result checkResult, gone string) (next diskCheck, reason string) {
	next = prev
	switch result {
	case checkUnder:
		next.failures = 0
	case checkOver:
		reason = "disk_quota"
	case checkNoAnswer, checkSkipped:
	case checkGone:
		reason = gone
	case checkFailed:
		if next.failures++; next.failures >= maxCheckFailures {
			reason = "disk_check_failed"
		}
	case checkTimedOut:
		next.failures++
		if prev.limit == len(checkLimits)-1 {
			reason = "disk_check_failed"
		} else {
			next.limit++
		}
	}
	return next, reason
}

// checkWait is how long a sandbox waits for its next check after a successful one that took this long.
// A slow check makes the other sandboxes wait, so it must not run every interval.
func checkWait(took time.Duration) time.Duration {
	if took <= time.Duration(checkLimits[0])*time.Second {
		return 0
	}
	return 4 * took
}
