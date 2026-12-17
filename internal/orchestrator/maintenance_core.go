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

// checkResult is how one disk check of a sandbox ended.
type checkResult int

const (
	checkUnder    checkResult = iota // the workspace is within its limit
	checkOver                        // it is over the limit
	checkFailed                      // no usable result, although the runtime answers and the sandbox runs
	checkNoAnswer                    // no usable result, and the runtime does not answer
	checkGone                        // no usable result, because the instance is stopped or missing
	checkSkipped                     // no check ran
)

// checkStep returns the failures in a row after this check and the reason to end the sandbox, if any.
// uncertain is the reason of the check itself. Only a successful check resets the count.
func checkStep(failures int, result checkResult, uncertain string) (next int, reason string) {
	switch result {
	case checkUnder:
		return 0, ""
	case checkOver:
		return failures, "disk_quota"
	case checkNoAnswer, checkSkipped:
		return failures, ""
	case checkGone:
		return failures, uncertain
	case checkFailed:
	}
	if failures+1 < maxCheckFailures {
		uncertain = ""
	}
	return failures + 1, uncertain
}
