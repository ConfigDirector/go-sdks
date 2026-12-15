package configdirector_test

import (
	"log/slog"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ConfigDirector/go-sdks/configdirector"
	"github.com/stretchr/testify/require"
)

func invalidContextKindErrorsFor(contextKind string, records []slog.Record) []slog.Record {
	var matching []slog.Record
	for _, record := range recordsAt(slog.LevelError, records) {
		if attributesOf(record)["contextKind"] == contextKind {
			matching = append(matching, record)
		}
	}
	return matching
}

func TestAStreamingClientWhoseConnectionIsRejectedConnectsAgainAfterTheFirstRejectionWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server := startSDKServerInTheBubble(t, standardPayload().json())
		server.answerTheNextRequestWith(http.StatusUnauthorized)
		newClientAgainst(t, server)
		rejectedConnection := await(t, server.requests)

		nextConnection := awaitFor(t, server.requests, time.Minute)

		require.Equal(t, streamPath, nextConnection.path)
		require.GreaterOrEqual(t, nextConnection.arrivedAt.Sub(rejectedConnection.arrivedAt), 30*time.Second)
		require.Less(t, nextConnection.arrivedAt.Sub(rejectedConnection.arrivedAt), time.Minute)
	})
}

func TestAStreamingClientWhoseConnectionIsRejectedBecomesReadyWithTheConfigsOfTheNextConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server := startSDKServerInTheBubble(t, standardPayload().json())
		server.answerTheNextRequestWith(http.StatusUnauthorized)
		ready := make(chan struct{})
		options := server.options()
		options.Hooks = configdirector.Hooks{OnReady: func() { close(ready) }}
		client := newClient(t, options)
		await(t, server.requests)

		awaitFor(t, ready, time.Minute)

		require.True(t, client.Ready())
		require.True(t, client.BoolValue("new-checkout", false, noUser))
	})
}

func TestAStreamingClientLogsOneErrorForTheFirstRejectionAndOneWarningForTheNext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server := startSDKServerInTheBubble(t, standardPayload().json())
		server.answerTheNextRequestsWith(2, http.StatusUnauthorized, "")
		logger, records := newLogger()
		options := server.options()
		options.Logger = logger
		newClient(t, options)
		await(t, server.requests)
		awaitFor(t, server.requests, time.Minute)

		awaitFor(t, server.requests, 2*time.Minute)
		synctest.Wait()

		require.Len(t, recordsAt(slog.LevelError, records()), 1)
		require.Len(t, recordsAt(slog.LevelWarn, records()), 1)
	})
}

func TestAPollingClientWhosePollsAreRejectedPollsAgainAfterTheLongerOfTheIntervalAndTheRejectionWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server := startSDKServerInTheBubble(t, standardPayload().json())
		server.answerTheNextRequestsWith(3, http.StatusNotFound, "")
		options := server.options()
		options.Connection.Mode = configdirector.ConnectionModePolling
		options.Connection.PollingInterval = time.Minute
		newClient(t, options)
		first := await(t, server.requests)

		second := awaitFor(t, server.requests, 2*time.Minute)
		third := awaitFor(t, server.requests, 3*time.Minute)
		fourth := awaitFor(t, server.requests, 5*time.Minute)

		require.Equal(t, time.Minute, second.arrivedAt.Sub(first.arrivedAt))
		require.GreaterOrEqual(t, fourth.arrivedAt.Sub(third.arrivedAt), 2*time.Minute)
		require.Less(t, fourth.arrivedAt.Sub(third.arrivedAt), 4*time.Minute)
	})
}

func TestAPollingClientWhosePollsAreRejectedBecomesReadyOnceAPollIsAccepted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server := startSDKServerInTheBubble(t, standardPayload().json())
		server.answerTheNextRequestsWith(2, http.StatusNotFound, "")
		ready := make(chan struct{})
		options := server.options()
		options.Connection.Mode = configdirector.ConnectionModePolling
		options.Connection.PollingInterval = time.Minute
		options.Hooks = configdirector.Hooks{OnReady: func() { close(ready) }}
		client := newClient(t, options)
		await(t, server.requests)

		awaitFor(t, ready, 4*time.Minute)

		require.True(t, client.Ready())
		require.True(t, client.BoolValue("new-checkout", false, noUser))
	})
}

func TestARejectedTelemetryReportPausesTelemetryAndTheNextReportHoldsOnlyWhatWasReadAfterThePause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server := startSDKServerInTheBubble(t, standardPayload().json())
		server.answerTelemetryWith(http.StatusUnauthorized)
		options := server.options()
		options.Telemetry.FlushInterval = 10 * time.Second
		client := newClient(t, options)
		waitForReady(t, client)
		client.BoolValue("new-checkout", false, noUser)
		awaitFor(t, server.telemetryRequests, firstScheduledFlushTimeout)
		server.answerTelemetryWith(http.StatusNoContent)
		client.StringValue("welcome-message", "fallback", noUser)
		time.Sleep(time.Minute)

		client.IntValue("max-items", 0, noUser)
		report := server.telemetryReportWithin(t, 20*time.Second)

		require.Equal(t, "max-items", onlyEventOf(t, report).Event.Key)
	})
}

func TestARejectedTelemetryReportLeavesTheStreamOpen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server := startSDKServerInTheBubble(t, standardPayload().json())
		server.answerTelemetryWith(http.StatusUnauthorized)
		client := newClientAgainst(t, server)
		waitForReady(t, client)
		client.BoolValue("new-checkout", false, noUser)
		awaitFor(t, server.telemetryRequests, firstScheduledFlushTimeout)
		synctest.Wait()

		server.send(fullPayload(textConfig("welcome-message", "Welcome back")).json())
		synctest.Wait()

		require.Equal(t, "Welcome back", client.StringValue("welcome-message", "fallback", noUser))
		require.Equal(t, streamPath, (<-server.requests).path)
		require.Empty(t, server.requests)
	})
}

func TestAnInvalidContextKindIsLoggedOnceDuringATelemetryPauseAndAgainAfterIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server := startSDKServerInTheBubble(t, standardPayload().json())
		server.answerTelemetryWith(http.StatusUnauthorized)
		logger, records := newLogger()
		options := server.options()
		options.Logger = logger
		client := newClient(t, options)
		waitForReady(t, client)
		client.BoolValue("new-checkout", false, noUser)
		awaitFor(t, server.telemetryRequests, firstScheduledFlushTimeout)
		synctest.Wait()
		client.BoolValue("new-checkout", false, proUserWithContextKind("Device"))
		client.BoolValue("new-checkout", false, proUserWithContextKind("Device"))
		time.Sleep(time.Minute)

		client.BoolValue("new-checkout", false, proUserWithContextKind("Device"))

		require.Len(t, invalidContextKindErrorsFor("Device", records()), 2)
	})
}
