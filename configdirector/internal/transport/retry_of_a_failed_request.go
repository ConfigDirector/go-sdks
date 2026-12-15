package transport

import (
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"math"
	"net/http"
	"time"
)

const (
	longestRejectionStep         = 60 * time.Minute
	largestReconnectStepExponent = 9
)

var doublingRejectionSteps = [...]time.Duration{
	1 * time.Minute,
	2 * time.Minute,
	4 * time.Minute,
	8 * time.Minute,
	16 * time.Minute,
	32 * time.Minute,
}

type retryKind int

const (
	rejectionReportedInFull retryKind = iota
	rejectionLoggedAsAWarning
	anotherFailure
)

type retry struct {
	kind             retryKind
	rejectionsInARow int
	wait             time.Duration
}

type failedRequest struct {
	requestRejected        bool
	rejectionsInARowBefore int
	failedAttemptsInARow   int
	randomFraction         float64
}

type failedPoll struct {
	pollRejected           bool
	rejectionsInARowBefore int
	randomFraction         float64
	pollingInterval        time.Duration
}

// TelemetryPause is how long telemetry pauses after a rejected report, with the number of reports
// rejected in a row that it counts.
type TelemetryPause struct {
	RejectedReportsInARow int
	Pause                 time.Duration
}

// IsRejectionStatus reports whether a response status rejects the request: a 4xx other than 429.
func IsRejectionStatus(status int) bool {
	return status >= 400 && status < 500 && status != http.StatusTooManyRequests
}

func retryOfAFailedRequest(request failedRequest) retry {
	if !request.requestRejected {
		return retry{
			kind:             anotherFailure,
			rejectionsInARow: request.rejectionsInARowBefore,
			wait:             waitSpreadOverStep(reconnectStep(request.failedAttemptsInARow), request.randomFraction),
		}
	}
	return retryOfARejectedRequest(request.rejectionsInARowBefore, request.randomFraction)
}

func retryOfAFailedPoll(poll failedPoll) retry {
	if !poll.pollRejected {
		return retry{kind: anotherFailure, rejectionsInARow: poll.rejectionsInARowBefore, wait: poll.pollingInterval}
	}
	rejected := retryOfARejectedRequest(poll.rejectionsInARowBefore, poll.randomFraction)
	rejected.wait = max(poll.pollingInterval, rejected.wait)
	return rejected
}

// TelemetryPauseAfterARejectedReport is the pause that follows a rejected telemetry report, the
// rejectedReportsInARowBefore + 1st in a row, on the rejection schedule. randomFraction, in [0, 1),
// places the pause between half its step and the whole step.
func TelemetryPauseAfterARejectedReport(rejectedReportsInARowBefore int, randomFraction float64) TelemetryPause {
	rejectedReportsInARow := rejectedReportsInARowBefore + 1
	return TelemetryPause{
		RejectedReportsInARow: rejectedReportsInARow,
		Pause:                 waitSpreadOverStep(rejectionStep(rejectedReportsInARow), randomFraction),
	}
}

// WaitInWords names a wait in whole seconds under a minute and in whole minutes from there, such
// as "45 seconds" or "1 minute".
func WaitInWords(wait time.Duration) string {
	wholeSeconds := int64(math.Round(wait.Seconds()))
	if wholeSeconds < 60 {
		return countInWords(wholeSeconds, "second")
	}
	return countInWords(int64(math.Round(wait.Minutes())), "minute")
}

// RandomFraction draws a number in [0, 1) that spreads a wait over the second half of its step.
func RandomFraction() float64 {
	var random [8]byte
	_, _ = rand.Read(random[:])
	return float64(binary.BigEndian.Uint64(random[:])>>11) / (1 << 53)
}

func retryOfARejectedRequest(rejectionsInARowBefore int, randomFraction float64) retry {
	rejectionsInARow := rejectionsInARowBefore + 1
	kind := rejectionLoggedAsAWarning
	if rejectionsInARowBefore == 0 {
		kind = rejectionReportedInFull
	}
	return retry{
		kind:             kind,
		rejectionsInARow: rejectionsInARow,
		wait:             waitSpreadOverStep(rejectionStep(rejectionsInARow), randomFraction),
	}
}

func rejectionStep(rejectionsInARow int) time.Duration {
	if rejectionsInARow > len(doublingRejectionSteps) {
		return longestRejectionStep
	}
	return doublingRejectionSteps[rejectionsInARow-1]
}

func reconnectStep(failedAttemptsInARow int) time.Duration {
	exponent := min(failedAttemptsInARow, largestReconnectStepExponent)
	return time.Duration(1<<exponent) * time.Second
}

func waitSpreadOverStep(step time.Duration, randomFraction float64) time.Duration {
	fixedHalfMilliseconds := step.Milliseconds() / 2
	spreadMilliseconds := int64(math.Floor(randomFraction * float64(fixedHalfMilliseconds)))
	return time.Duration(fixedHalfMilliseconds+spreadMilliseconds) * time.Millisecond
}

func countInWords(count int64, unit string) string {
	if count == 1 {
		return fmt.Sprintf("%d %s", count, unit)
	}
	return fmt.Sprintf("%d %ss", count, unit)
}

func rejectionLogMessage(status int, wait time.Duration) string {
	return fmt.Sprintf("Connection failed with status: %d. The client will try again in %s.", status, WaitInWords(wait))
}

func repeatedRejectionLogMessage(status int, wait time.Duration) string {
	return fmt.Sprintf("Connection failed with status: %d again. The client will try again in %s.", status, WaitInWords(wait))
}
