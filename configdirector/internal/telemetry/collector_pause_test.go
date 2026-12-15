package telemetry

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ConfigDirector/go-sdks/configdirector/internal/transport"
	"github.com/stretchr/testify/require"
)

const (
	tenSecondFlushInterval = 10 * time.Second
	shortestFirstPause     = 30 * time.Second
	oneSecondIntoThePause  = time.Second
)

type answeringSDKServer struct {
	mutex          sync.Mutex
	statusesInTurn []int
	reports        []sentReport
	heldAnswer     chan struct{}
}

func answeringReportsInTurn(statusesInTurn ...int) *answeringSDKServer {
	return &answeringSDKServer{statusesInTurn: statusesInTurn}
}

func (server *answeringSDKServer) holdingTheFirstAnswer() *answeringSDKServer {
	server.heldAnswer = make(chan struct{})
	return server
}

func (server *answeringSDKServer) RoundTrip(request *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(request.Body)
	if err != nil {
		return nil, err
	}
	var report sentReport
	if err := json.Unmarshal(body, &report); err != nil {
		return nil, err
	}

	server.mutex.Lock()
	server.reports = append(server.reports, report)
	answered := len(server.reports)
	status := server.statusesInTurn[min(answered, len(server.statusesInTurn))-1]
	heldAnswer := server.heldAnswer
	server.mutex.Unlock()

	if answered == 1 && heldAnswer != nil {
		<-heldAnswer
	}
	return &http.Response{StatusCode: status, Body: http.NoBody, Header: http.Header{}, Request: request}, nil
}

func (server *answeringSDKServer) answerTheHeldReport() {
	close(server.heldAnswer)
}

func (server *answeringSDKServer) reportsSent() []sentReport {
	server.mutex.Lock()
	defer server.mutex.Unlock()
	return append([]sentReport{}, server.reports...)
}

func (server *answeringSDKServer) secondReportSent(t *testing.T) sentReport {
	t.Helper()
	reports := server.reportsSent()
	require.Len(t, reports, 2)
	return reports[1]
}

type lockedLog struct {
	mutex  sync.Mutex
	logged bytes.Buffer
}

func (log *lockedLog) Write(line []byte) (int, error) {
	log.mutex.Lock()
	defer log.mutex.Unlock()
	return log.logged.Write(line)
}

func (log *lockedLog) warningMessages(t *testing.T) []string {
	t.Helper()
	log.mutex.Lock()
	logged := bytes.NewBuffer(append([]byte{}, log.logged.Bytes()...))
	log.mutex.Unlock()
	messages := []string{}
	for _, record := range warningsIn(t, logged) {
		messages = append(messages, record.Message)
	}
	return messages
}

type collectorUnderTest struct {
	*Collector
	server *answeringSDKServer
	log    *lockedLog
}

func startCollectorFlushingEveryTenSecondsWithEventQueueLimit(t *testing.T, server *answeringSDKServer, eventQueueLimit int) collectorUnderTest {
	t.Helper()
	log := &lockedLog{}
	collector := newCollector(Options{
		Transport: transport.Options{
			SDKKey:      "sdk-key",
			BaseURL:     "http://sdk.example",
			MetaContext: transport.MetaContext{SDKName: "tests", SDKVersion: "1.0.0"},
			HTTPClient:  &http.Client{Transport: server},
			Logger:      slog.New(slog.NewJSONHandler(log, nil)),
		},
		EventQueueLimit: eventQueueLimit,
		FlushInterval:   tenSecondFlushInterval,
	})
	collector.randomFraction = func() float64 { return 0 }
	go collector.run()
	t.Cleanup(collector.Close)
	return collectorUnderTest{Collector: collector, server: server, log: log}
}

func startCollectorFlushingEveryTenSeconds(t *testing.T, server *answeringSDKServer) collectorUnderTest {
	t.Helper()
	return startCollectorFlushingEveryTenSecondsWithEventQueueLimit(t, server, 100)
}

func booleanEvaluationOf(key string) Evaluation {
	return Evaluation{Key: key, ConfigType: "boolean", DefaultValue: ValueOf("false", false, ""), RequestedType: "boolean", EvaluatedValue: ValueOf("true", false, ""), Reason: "found-match"}
}

func contextWithID(id string) Context {
	return Context{ID: id, Kind: "user"}
}

func (collector collectorUnderTest) evaluated(key string) {
	collector.Record(booleanEvaluationOf(key), Context{})
}

func (collector collectorUnderTest) evaluatedFor(key string, context Context) {
	collector.Record(booleanEvaluationOf(key), context)
}

func (collector collectorUnderTest) tracked(name string) {
	collector.RecordTrackedEvent(AdmitTrackedEvent(TrackCall{Name: name, HappenedAt: time.Now()}))
}

func advanceTheClockBy(duration time.Duration) {
	time.Sleep(duration)
	synctest.Wait()
}

func evaluatedKeysOf(report sentReport) []string {
	keys := []string{}
	for _, entry := range report.AggregatedEvents.EvaluatedConfig {
		keys = append(keys, entry.Event.Key)
	}
	return keys
}

func capturedContextIDsOf(t *testing.T, report sentReport) []string {
	t.Helper()
	ids := []string{}
	for _, captured := range report.DiscreteEvents.CapturedContexts {
		var context struct {
			ID string `json:"id"`
		}
		require.NoError(t, json.Unmarshal(captured, &context))
		ids = append(ids, context.ID)
	}
	return ids
}

func TestNoReportIsSentDuringThePauseAfterA401(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		collector := startCollectorFlushingEveryTenSeconds(t, answeringReportsInTurn(http.StatusUnauthorized, http.StatusNoContent))
		collector.evaluated("evaluated-before-the-rejection")
		advanceTheClockBy(initialFlushDelay + oneSecondIntoThePause)
		collector.evaluated("evaluated-during-the-pause")

		advanceTheClockBy(shortestFirstPause - oneSecondIntoThePause - time.Millisecond)

		require.Len(t, collector.server.reportsSent(), 1)
	})
}

func TestTheReportAfterThePauseHoldsOnlyWhatWasEvaluatedAfterThePauseEnded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		collector := startCollectorFlushingEveryTenSeconds(t, answeringReportsInTurn(http.StatusUnauthorized, http.StatusNoContent))
		collector.evaluated("evaluated-before-the-rejection")
		advanceTheClockBy(initialFlushDelay + oneSecondIntoThePause)
		collector.evaluated("evaluated-during-the-pause")
		advanceTheClockBy(shortestFirstPause - oneSecondIntoThePause)

		collector.evaluated("evaluated-after-the-pause")
		advanceTheClockBy(tenSecondFlushInterval)

		require.Equal(t, []string{"evaluated-after-the-pause"}, evaluatedKeysOf(collector.server.secondReportSent(t)))
	})
}

func TestTheReportAfterThePauseHoldsNoContextCapturedDuringThePause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		collector := startCollectorFlushingEveryTenSeconds(t, answeringReportsInTurn(http.StatusUnauthorized, http.StatusNoContent))
		collector.evaluated("evaluated-before-the-rejection")
		advanceTheClockBy(initialFlushDelay + oneSecondIntoThePause)
		collector.evaluatedFor("new-checkout", contextWithID("seen-during-the-pause"))
		advanceTheClockBy(shortestFirstPause - oneSecondIntoThePause)

		collector.evaluatedFor("new-checkout", contextWithID("seen-after-the-pause"))
		advanceTheClockBy(tenSecondFlushInterval)

		require.Equal(t, []string{"seen-after-the-pause"}, capturedContextIDsOf(t, collector.server.secondReportSent(t)))
	})
}

func trackedEventNamesOf(t *testing.T, report sentReport) []string {
	t.Helper()
	names := []string{}
	for _, tracked := range report.DiscreteEvents.TrackedEvents {
		var event struct {
			Name string `json:"name"`
		}
		require.NoError(t, json.Unmarshal(tracked, &event))
		names = append(names, event.Name)
	}
	return names
}

func TestTheReportAfterThePauseHoldsNoEventTrackedDuringThePause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		collector := startCollectorFlushingEveryTenSeconds(t, answeringReportsInTurn(http.StatusUnauthorized, http.StatusNoContent))
		collector.evaluated("evaluated-before-the-rejection")
		advanceTheClockBy(initialFlushDelay + oneSecondIntoThePause)
		collector.tracked("tracked-during-the-pause")
		advanceTheClockBy(shortestFirstPause - oneSecondIntoThePause)

		collector.tracked("tracked-after-the-pause")
		advanceTheClockBy(tenSecondFlushInterval)

		require.Equal(t, []string{"tracked-after-the-pause"}, trackedEventNamesOf(t, collector.server.secondReportSent(t)))
	})
}

func TestTheReportAfterThePauseHoldsNoInvalidContextKindRecordedDuringThePause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		collector := startCollectorFlushingEveryTenSeconds(t, answeringReportsInTurn(http.StatusUnauthorized, http.StatusNoContent))
		collector.evaluated("evaluated-before-the-rejection")
		advanceTheClockBy(initialFlushDelay + oneSecondIntoThePause)
		collector.RecordInvalidContext("Tenant")
		advanceTheClockBy(shortestFirstPause - oneSecondIntoThePause)

		collector.evaluated("evaluated-after-the-pause")
		advanceTheClockBy(tenSecondFlushInterval)

		require.Empty(t, collector.server.secondReportSent(t).AggregatedEvents.InvalidContext)
	})
}

func TestAnInvalidContextKindRecordedDuringThePauseSendsNoReport(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		collector := startCollectorFlushingEveryTenSeconds(t, answeringReportsInTurn(http.StatusUnauthorized, http.StatusNoContent))
		collector.evaluated("evaluated-before-the-rejection")
		advanceTheClockBy(initialFlushDelay + oneSecondIntoThePause)
		collector.RecordInvalidContext("Tenant")

		advanceTheClockBy(shortestFirstPause - oneSecondIntoThePause + tenSecondFlushInterval)

		require.Len(t, collector.server.reportsSent(), 1)
	})
}

func TestAnInvalidContextKindIsSampledAgainAfterThePauseThoughItWasSampledDuringThePause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		collector := startCollectorFlushingEveryTenSeconds(t, answeringReportsInTurn(http.StatusUnauthorized, http.StatusNoContent))
		collector.evaluated("evaluated-before-the-rejection")
		advanceTheClockBy(initialFlushDelay + oneSecondIntoThePause)
		require.Equal(t, InvalidContextSampled, collector.RecordInvalidContext("Tenant"))
		require.Equal(t, InvalidContextAlreadySampled, collector.RecordInvalidContext("Tenant"))
		advanceTheClockBy(shortestFirstPause - oneSecondIntoThePause)

		recording := collector.RecordInvalidContext("Tenant")

		require.Equal(t, InvalidContextSampled, recording)
	})
}

func TestNothingEvaluatedDuringThePauseIsCountedAsDropped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		collector := startCollectorFlushingEveryTenSecondsWithEventQueueLimit(t, answeringReportsInTurn(http.StatusUnauthorized, http.StatusNoContent), 2)
		collector.evaluated("evaluated-before-the-rejection")
		advanceTheClockBy(initialFlushDelay + oneSecondIntoThePause)
		collector.evaluated("evaluated-during-the-pause")
		collector.evaluated("also-evaluated-during-the-pause")
		advanceTheClockBy(shortestFirstPause - oneSecondIntoThePause)

		collector.evaluated("evaluated-after-the-pause")
		advanceTheClockBy(tenSecondFlushInterval)

		require.Equal(t, 0, collector.server.secondReportSent(t).DroppedEvents.EvaluatedConfig)
	})
}

func pauseAfterAnEvaluationWhileTheRejectedReportIsInFlight(t *testing.T) collectorUnderTest {
	t.Helper()
	collector := startCollectorFlushingEveryTenSeconds(t, answeringReportsInTurn(http.StatusUnauthorized, http.StatusNoContent).holdingTheFirstAnswer())
	collector.evaluated("evaluated-before-the-rejection")
	advanceTheClockBy(initialFlushDelay)
	collector.evaluatedFor("evaluated-while-in-flight", contextWithID("seen-while-in-flight"))
	collector.server.answerTheHeldReport()
	advanceTheClockBy(shortestFirstPause)
	return collector
}

func TestTheReportAfterThePauseHoldsNoEvaluationMadeWhileTheRejectedReportWasInFlight(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		collector := pauseAfterAnEvaluationWhileTheRejectedReportIsInFlight(t)

		collector.evaluated("evaluated-after-the-pause")
		advanceTheClockBy(tenSecondFlushInterval)

		require.Equal(t, []string{"evaluated-after-the-pause"}, evaluatedKeysOf(collector.server.secondReportSent(t)))
	})
}

func TestTheReportAfterThePauseHoldsNoContextCapturedWhileTheRejectedReportWasInFlight(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		collector := pauseAfterAnEvaluationWhileTheRejectedReportIsInFlight(t)

		collector.evaluated("evaluated-after-the-pause")
		advanceTheClockBy(tenSecondFlushInterval)

		require.Empty(t, capturedContextIDsOf(t, collector.server.secondReportSent(t)))
	})
}

func TestARejectedReportIsLoggedAsOneWarningNamingTheStatusAndThePause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		collector := startCollectorFlushingEveryTenSeconds(t, answeringReportsInTurn(http.StatusUnauthorized, http.StatusNoContent))
		collector.evaluated("evaluated-before-the-rejection")

		advanceTheClockBy(initialFlushDelay)

		require.Equal(t, []string{"A telemetry report was rejected with status 401. Telemetry is paused for 30 seconds."}, collector.log.warningMessages(t))
	})
}

func TestA404PausesTelemetryAsA401Does(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		collector := startCollectorFlushingEveryTenSeconds(t, answeringReportsInTurn(http.StatusNotFound, http.StatusNoContent))
		collector.evaluated("evaluated-before-the-rejection")

		advanceTheClockBy(initialFlushDelay)

		require.Equal(t, []string{"A telemetry report was rejected with status 404. Telemetry is paused for 30 seconds."}, collector.log.warningMessages(t))
	})
}

func TestASecondRejectedReportInARowPausesTelemetryForAMinute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		collector := startCollectorFlushingEveryTenSeconds(t, answeringReportsInTurn(http.StatusUnauthorized))
		collector.evaluated("evaluated-before-the-rejection")
		advanceTheClockBy(initialFlushDelay + shortestFirstPause)

		collector.evaluated("evaluated-after-the-pause")
		advanceTheClockBy(tenSecondFlushInterval)

		require.Equal(t, []string{
			"A telemetry report was rejected with status 401. Telemetry is paused for 30 seconds.",
			"A telemetry report was rejected with status 401. Telemetry is paused for 1 minute.",
		}, collector.log.warningMessages(t))
	})
}

func TestAnAcceptedReportStartsThePausesOverAtTheShortest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		collector := startCollectorFlushingEveryTenSeconds(t, answeringReportsInTurn(http.StatusUnauthorized, http.StatusNoContent, http.StatusUnauthorized))
		collector.evaluated("evaluated-before-the-rejection")
		advanceTheClockBy(initialFlushDelay + shortestFirstPause)
		collector.evaluated("evaluated-after-the-pause")
		advanceTheClockBy(tenSecondFlushInterval)

		collector.evaluated("evaluated-after-the-accepted-report")
		advanceTheClockBy(tenSecondFlushInterval)

		require.Equal(t, []string{
			"A telemetry report was rejected with status 401. Telemetry is paused for 30 seconds.",
			"A telemetry report was rejected with status 401. Telemetry is paused for 30 seconds.",
		}, collector.log.warningMessages(t))
	})
}

func TestARejectionThatFollowsA500KeepsTheLongerPause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		collector := startCollectorFlushingEveryTenSeconds(t, answeringReportsInTurn(http.StatusUnauthorized, http.StatusInternalServerError, http.StatusUnauthorized))
		collector.evaluated("evaluated-before-the-rejection")
		advanceTheClockBy(initialFlushDelay + shortestFirstPause)
		collector.evaluated("evaluated-after-the-pause")
		advanceTheClockBy(tenSecondFlushInterval)

		collector.evaluated("evaluated-after-the-500")
		advanceTheClockBy(tenSecondFlushInterval)

		require.Equal(t, []string{
			"A telemetry report was rejected with status 401. Telemetry is paused for 30 seconds.",
			"The SDK server answered the telemetry report with an error; the events in it are discarded",
			"A telemetry report was rejected with status 401. Telemetry is paused for 1 minute.",
		}, collector.log.warningMessages(t))
	})
}

func TestClosingDuringThePauseSendsNoReport(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		collector := startCollectorFlushingEveryTenSeconds(t, answeringReportsInTurn(http.StatusUnauthorized, http.StatusNoContent))
		collector.evaluated("evaluated-before-the-rejection")
		advanceTheClockBy(initialFlushDelay)
		collector.RecordInvalidContext("Tenant")

		collector.Close()
		advanceTheClockBy(shortestFirstPause + tenSecondFlushInterval)

		require.Len(t, collector.server.reportsSent(), 1)
	})
}

func TestARejectionArrivingAfterCloseIsLoggedAsOneWarningNamingOnlyTheRejection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		collector := startCollectorFlushingEveryTenSeconds(t, answeringReportsInTurn(http.StatusUnauthorized, http.StatusNoContent).holdingTheFirstAnswer())
		collector.evaluated("evaluated-before-the-rejection")
		advanceTheClockBy(initialFlushDelay)
		closed := make(chan struct{})
		go func() {
			collector.Close()
			close(closed)
		}()
		synctest.Wait()

		collector.server.answerTheHeldReport()
		<-closed

		require.Equal(t, []string{"A telemetry report was rejected with status 401."}, collector.log.warningMessages(t))
	})
}

func TestARejectedReportSentOnCloseIsLoggedAsOneWarningNamingOnlyTheRejection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		collector := startCollectorFlushingEveryTenSeconds(t, answeringReportsInTurn(http.StatusUnauthorized))
		collector.evaluated("evaluated-before-close")

		collector.Close()

		require.Equal(t, []string{"A telemetry report was rejected with status 401."}, collector.log.warningMessages(t))
	})
}

func TestCollectingGoesOnAfterA413(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		collector := startCollectorFlushingEveryTenSeconds(t, answeringReportsInTurn(http.StatusRequestEntityTooLarge, http.StatusNoContent))
		collector.evaluated("evaluated-before-the-413")
		advanceTheClockBy(initialFlushDelay)

		collector.evaluated("evaluated-after-the-413")
		advanceTheClockBy(tenSecondFlushInterval)

		require.Equal(t, []string{"evaluated-after-the-413"}, evaluatedKeysOf(collector.server.secondReportSent(t)))
	})
}

func TestCollectingGoesOnAfterA429(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		collector := startCollectorFlushingEveryTenSeconds(t, answeringReportsInTurn(http.StatusTooManyRequests, http.StatusNoContent))
		collector.evaluated("evaluated-before-the-429")
		advanceTheClockBy(initialFlushDelay)

		collector.evaluated("evaluated-after-the-429")
		advanceTheClockBy(tenSecondFlushInterval)

		require.Equal(t, []string{"evaluated-after-the-429"}, evaluatedKeysOf(collector.server.secondReportSent(t)))
	})
}
