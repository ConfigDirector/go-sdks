package transport

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const (
	randomFractionOfTheShortestWait = 0
	randomFractionOfTheLongestWait  = 1 - 0x1p-53
)

func rejection(rejectionsInARowBefore int, randomFraction float64) retry {
	return retryOfAFailedRequest(failedRequest{
		requestRejected:        true,
		rejectionsInARowBefore: rejectionsInARowBefore,
		failedAttemptsInARow:   rejectionsInARowBefore + 1,
		randomFraction:         randomFraction,
	})
}

func anotherFailureAfter(failedAttemptsInARow int, randomFraction float64) retry {
	return retryOfAFailedRequest(failedRequest{
		requestRejected:        false,
		rejectionsInARowBefore: 0,
		failedAttemptsInARow:   failedAttemptsInARow,
		randomFraction:         randomFraction,
	})
}

func TestA400IsARejection(t *testing.T) {
	require.True(t, IsRejectionStatus(400))
}

func TestA401IsARejection(t *testing.T) {
	require.True(t, IsRejectionStatus(401))
}

func TestA404IsARejection(t *testing.T) {
	require.True(t, IsRejectionStatus(404))
}

func TestA499IsARejection(t *testing.T) {
	require.True(t, IsRejectionStatus(499))
}

func TestA429IsNotARejection(t *testing.T) {
	require.False(t, IsRejectionStatus(429))
}

func TestA500IsNotARejection(t *testing.T) {
	require.False(t, IsRejectionStatus(500))
}

func TestA200IsNotARejection(t *testing.T) {
	require.False(t, IsRejectionStatus(200))
}

func TestTheWaitAfterTheFirstRejectionIsAtLeast30Seconds(t *testing.T) {
	require.Equal(t, 30_000*time.Millisecond, rejection(0, randomFractionOfTheShortestWait).wait)
}

func TestTheWaitAfterTheFirstRejectionIsUnder1Minute(t *testing.T) {
	require.Equal(t, 59_999*time.Millisecond, rejection(0, randomFractionOfTheLongestWait).wait)
}

func TestTheWaitAfterTheSecondRejectionInARowIsAtLeast1Minute(t *testing.T) {
	require.Equal(t, 60_000*time.Millisecond, rejection(1, randomFractionOfTheShortestWait).wait)
}

func TestTheWaitAfterTheSecondRejectionInARowIsUnder2Minutes(t *testing.T) {
	require.Equal(t, 119_999*time.Millisecond, rejection(1, randomFractionOfTheLongestWait).wait)
}

func TestTheWaitAfterTheThirdRejectionInARowIsAtLeast2Minutes(t *testing.T) {
	require.Equal(t, 120_000*time.Millisecond, rejection(2, randomFractionOfTheShortestWait).wait)
}

func TestTheWaitAfterTheThirdRejectionInARowIsUnder4Minutes(t *testing.T) {
	require.Equal(t, 239_999*time.Millisecond, rejection(2, randomFractionOfTheLongestWait).wait)
}

func TestTheWaitAfterTheFourthRejectionInARowIsAtLeast4Minutes(t *testing.T) {
	require.Equal(t, 240_000*time.Millisecond, rejection(3, randomFractionOfTheShortestWait).wait)
}

func TestTheWaitAfterTheFourthRejectionInARowIsUnder8Minutes(t *testing.T) {
	require.Equal(t, 479_999*time.Millisecond, rejection(3, randomFractionOfTheLongestWait).wait)
}

func TestTheWaitAfterTheFifthRejectionInARowIsAtLeast8Minutes(t *testing.T) {
	require.Equal(t, 480_000*time.Millisecond, rejection(4, randomFractionOfTheShortestWait).wait)
}

func TestTheWaitAfterTheFifthRejectionInARowIsUnder16Minutes(t *testing.T) {
	require.Equal(t, 959_999*time.Millisecond, rejection(4, randomFractionOfTheLongestWait).wait)
}

func TestTheWaitAfterTheSixthRejectionInARowIsAtLeast16Minutes(t *testing.T) {
	require.Equal(t, 960_000*time.Millisecond, rejection(5, randomFractionOfTheShortestWait).wait)
}

func TestTheWaitAfterTheSixthRejectionInARowIsUnder32Minutes(t *testing.T) {
	require.Equal(t, 1_919_999*time.Millisecond, rejection(5, randomFractionOfTheLongestWait).wait)
}

func TestTheWaitAfterTheSeventhRejectionInARowIsAtLeast30Minutes(t *testing.T) {
	require.Equal(t, 1_800_000*time.Millisecond, rejection(6, randomFractionOfTheShortestWait).wait)
}

func TestTheWaitAfterTheSeventhRejectionInARowIsUnder60Minutes(t *testing.T) {
	require.Equal(t, 3_599_999*time.Millisecond, rejection(6, randomFractionOfTheLongestWait).wait)
}

func TestTheWaitAfterTheTwentiethRejectionInARowIsAtLeast30Minutes(t *testing.T) {
	require.Equal(t, 1_800_000*time.Millisecond, rejection(19, randomFractionOfTheShortestWait).wait)
}

func TestTheWaitAfterTheTwentiethRejectionInARowIsUnder60Minutes(t *testing.T) {
	require.Equal(t, 3_599_999*time.Millisecond, rejection(19, randomFractionOfTheLongestWait).wait)
}

func TestARejectionCountsInTheRun(t *testing.T) {
	require.Equal(t, 4, rejection(3, randomFractionOfTheShortestWait).rejectionsInARow)
}

func TestTheFirstRejectionOfARunIsReportedInFull(t *testing.T) {
	require.Equal(t, rejectionReportedInFull, rejection(0, randomFractionOfTheShortestWait).kind)
}

func TestALaterRejectionOfARunIsLoggedAsAWarning(t *testing.T) {
	require.Equal(t, rejectionLoggedAsAWarning, rejection(1, randomFractionOfTheShortestWait).kind)
}

func TestTheWaitAfterTheFirstFailedAttemptIsAtLeast1Second(t *testing.T) {
	require.Equal(t, 1_000*time.Millisecond, anotherFailureAfter(1, randomFractionOfTheShortestWait).wait)
}

func TestTheWaitAfterTheFirstFailedAttemptIsUnder2Seconds(t *testing.T) {
	require.Equal(t, 1_999*time.Millisecond, anotherFailureAfter(1, randomFractionOfTheLongestWait).wait)
}

func TestTheWaitAfterTheThirdFailedAttemptInARowIsAtLeast4Seconds(t *testing.T) {
	require.Equal(t, 4_000*time.Millisecond, anotherFailureAfter(3, randomFractionOfTheShortestWait).wait)
}

func TestTheWaitAfterTheThirdFailedAttemptInARowIsUnder8Seconds(t *testing.T) {
	require.Equal(t, 7_999*time.Millisecond, anotherFailureAfter(3, randomFractionOfTheLongestWait).wait)
}

func TestTheWaitAfterTheNinthFailedAttemptInARowIsAtLeast256Seconds(t *testing.T) {
	require.Equal(t, 256_000*time.Millisecond, anotherFailureAfter(9, randomFractionOfTheShortestWait).wait)
}

func TestTheWaitAfterTheNinthFailedAttemptInARowIsUnder512Seconds(t *testing.T) {
	require.Equal(t, 511_999*time.Millisecond, anotherFailureAfter(9, randomFractionOfTheLongestWait).wait)
}

func TestTheWaitAfterTheThirtiethFailedAttemptInARowIsAtLeast256Seconds(t *testing.T) {
	require.Equal(t, 256_000*time.Millisecond, anotherFailureAfter(30, randomFractionOfTheShortestWait).wait)
}

func TestTheWaitAfterTheThirtiethFailedAttemptInARowIsUnder512Seconds(t *testing.T) {
	require.Equal(t, 511_999*time.Millisecond, anotherFailureAfter(30, randomFractionOfTheLongestWait).wait)
}

func TestAnotherFailureIsNotARejection(t *testing.T) {
	require.Equal(t, anotherFailure, anotherFailureAfter(1, randomFractionOfTheShortestWait).kind)
}

func TestAnotherFailureLeavesTheCountOfRejectionsInARowAsItWas(t *testing.T) {
	retry := retryOfAFailedRequest(failedRequest{
		requestRejected:        false,
		rejectionsInARowBefore: 3,
		failedAttemptsInARow:   4,
		randomFraction:         randomFractionOfTheShortestWait,
	})

	require.Equal(t, 3, retry.rejectionsInARow)
}

func TestTheSecondRejectedPollInARowWaitsOutTheRejectionWaitWhenItIsLongerThanThePollingInterval(t *testing.T) {
	retry := retryOfAFailedPoll(failedPoll{
		pollRejected:           true,
		rejectionsInARowBefore: 1,
		randomFraction:         randomFractionOfTheShortestWait,
		pollingInterval:        30 * time.Second,
	})

	require.Equal(t, 60*time.Second, retry.wait)
}

func TestARejectedPollWaitsOutThePollingIntervalWhenItIsLongerThanTheRejectionWait(t *testing.T) {
	retry := retryOfAFailedPoll(failedPoll{
		pollRejected:           true,
		rejectionsInARowBefore: 0,
		randomFraction:         randomFractionOfTheLongestWait,
		pollingInterval:        300 * time.Second,
	})

	require.Equal(t, 300*time.Second, retry.wait)
}

func TestTheSeventhRejectedPollInARowWaitsUpTo60Minutes(t *testing.T) {
	retry := retryOfAFailedPoll(failedPoll{
		pollRejected:           true,
		rejectionsInARowBefore: 6,
		randomFraction:         randomFractionOfTheLongestWait,
		pollingInterval:        300 * time.Second,
	})

	require.Equal(t, 3_599_999*time.Millisecond, retry.wait)
}

func TestARejectedPollAddsOneToTheRejectionsInARow(t *testing.T) {
	retry := retryOfAFailedPoll(failedPoll{
		pollRejected:           true,
		rejectionsInARowBefore: 2,
		randomFraction:         randomFractionOfTheShortestWait,
		pollingInterval:        30 * time.Second,
	})

	require.Equal(t, 3, retry.rejectionsInARow)
}

func TestTheFirstRejectedPollOfARunIsReportedInFull(t *testing.T) {
	retry := retryOfAFailedPoll(failedPoll{
		pollRejected:           true,
		rejectionsInARowBefore: 0,
		randomFraction:         randomFractionOfTheShortestWait,
		pollingInterval:        30 * time.Second,
	})

	require.Equal(t, rejectionReportedInFull, retry.kind)
}

func TestALaterRejectedPollOfARunIsLoggedAsAWarning(t *testing.T) {
	retry := retryOfAFailedPoll(failedPoll{
		pollRejected:           true,
		rejectionsInARowBefore: 1,
		randomFraction:         randomFractionOfTheShortestWait,
		pollingInterval:        30 * time.Second,
	})

	require.Equal(t, rejectionLoggedAsAWarning, retry.kind)
}

func TestAPollThatFailedWithoutBeingRejectedIsAnotherFailure(t *testing.T) {
	retry := retryOfAFailedPoll(failedPoll{
		pollRejected:           false,
		rejectionsInARowBefore: 0,
		randomFraction:         randomFractionOfTheShortestWait,
		pollingInterval:        30 * time.Second,
	})

	require.Equal(t, anotherFailure, retry.kind)
}

func TestAPollThatFailedWithoutBeingRejectedWaitsThePollingInterval(t *testing.T) {
	retry := retryOfAFailedPoll(failedPoll{
		pollRejected:           false,
		rejectionsInARowBefore: 2,
		randomFraction:         randomFractionOfTheLongestWait,
		pollingInterval:        30 * time.Second,
	})

	require.Equal(t, 30*time.Second, retry.wait)
}

func TestAPollThatFailedWithoutBeingRejectedLeavesTheRejectionsInARowAsTheyWere(t *testing.T) {
	retry := retryOfAFailedPoll(failedPoll{
		pollRejected:           false,
		rejectionsInARowBefore: 3,
		randomFraction:         randomFractionOfTheShortestWait,
		pollingInterval:        30 * time.Second,
	})

	require.Equal(t, 3, retry.rejectionsInARow)
}

func TestTheTelemetryPauseAfterTheFirstRejectedReportIsAtLeast30Seconds(t *testing.T) {
	pause := TelemetryPauseAfterARejectedReport(0, randomFractionOfTheShortestWait)

	require.Equal(t, 30_000*time.Millisecond, pause.Pause)
}

func TestTheTelemetryPauseAfterTheFirstRejectedReportIsUnder1Minute(t *testing.T) {
	pause := TelemetryPauseAfterARejectedReport(0, randomFractionOfTheLongestWait)

	require.Equal(t, 59_999*time.Millisecond, pause.Pause)
}

func TestTheTelemetryPauseAfterTheThirdRejectedReportInARowIsAtLeast2Minutes(t *testing.T) {
	pause := TelemetryPauseAfterARejectedReport(2, randomFractionOfTheShortestWait)

	require.Equal(t, 120_000*time.Millisecond, pause.Pause)
}

func TestTheTelemetryPauseAfterTheTwentiethRejectedReportInARowIsUnder60Minutes(t *testing.T) {
	pause := TelemetryPauseAfterARejectedReport(19, randomFractionOfTheLongestWait)

	require.Equal(t, 3_599_999*time.Millisecond, pause.Pause)
}

func TestATelemetryPauseCountsTheRejectedReportInTheRun(t *testing.T) {
	pause := TelemetryPauseAfterARejectedReport(2, randomFractionOfTheShortestWait)

	require.Equal(t, 3, pause.RejectedReportsInARow)
}

func TestWaitInWordsNamesAWaitUnderAMinuteInWholeSeconds(t *testing.T) {
	require.Equal(t, "43 seconds", WaitInWords(43_200*time.Millisecond))
}

func TestWaitInWordsNamesAWaitOfOneSecondInTheSingular(t *testing.T) {
	require.Equal(t, "1 second", WaitInWords(time.Second))
}

func TestWaitInWordsNamesAWaitThatRoundsUpToSixtySecondsAsAMinute(t *testing.T) {
	require.Equal(t, "1 minute", WaitInWords(59_999*time.Millisecond))
}

func TestWaitInWordsNamesAWaitOfAMinuteInTheSingular(t *testing.T) {
	require.Equal(t, "1 minute", WaitInWords(time.Minute))
}

func TestWaitInWordsNamesALongerWaitInWholeMinutes(t *testing.T) {
	require.Equal(t, "45 minutes", WaitInWords(45*time.Minute))
}
