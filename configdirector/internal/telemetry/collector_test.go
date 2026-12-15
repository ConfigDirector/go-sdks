package telemetry

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ConfigDirector/go-sdks/configdirector/internal/transport"
	"github.com/stretchr/testify/require"
)

var (
	largestValue   = strings.Repeat("あ", 500)
	largestTraits  = map[string]any{"note": strings.Repeat("a", 65_536-len(`{"note":""}`))}
	largestDetails = map[string]any{"note": strings.Repeat("d", 1_024-len(`{"note":""}`))}
)

type telemetryServer struct {
	*httptest.Server
	bodies chan []byte
}

type loggedWarning struct {
	Message                     string `json:"msg"`
	EvaluationsNotReported      int    `json:"evaluationsNotReported"`
	CapturedContextsNotReported int    `json:"capturedContextsNotReported"`
}

type sentInvalidContextEntry struct {
	Count int `json:"count"`
	Event struct {
		Reason string `json:"reason"`
	} `json:"event"`
}

type loggedSentReport struct {
	Message         string `json:"msg"`
	Evaluations     int    `json:"evaluations"`
	Contexts        int    `json:"contexts"`
	InvalidContexts int    `json:"invalidContexts"`
	TrackedEvents   int    `json:"trackedEvents"`
}

func startTelemetryServer(t *testing.T) *telemetryServer {
	t.Helper()
	server := &telemetryServer{bodies: make(chan []byte, 8)}
	server.Server = httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		body, _ := io.ReadAll(request.Body)
		server.bodies <- body
		writer.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)
	return server
}

func collectorAtEventQueueLimit100000ReportingTo(server *telemetryServer, logged *bytes.Buffer) *Collector {
	return newCollector(Options{
		Transport: transport.Options{
			SDKKey:      "sdk-key",
			BaseURL:     server.URL,
			MetaContext: transport.MetaContext{SDKName: "tests", SDKVersion: "1.0.0"},
			HTTPClient:  server.Client(),
			Logger:      slog.New(slog.NewJSONHandler(logged, &slog.HandlerOptions{Level: slog.LevelDebug})),
		},
		EventQueueLimit: 100_000,
		FlushInterval:   time.Hour,
	})
}

func (server *telemetryServer) onlyBodyReceived(t *testing.T) []byte {
	t.Helper()
	require.Len(t, server.bodies, 1)
	return <-server.bodies
}

func loggedRecordsAt[Record any](t *testing.T, level slog.Level, logged *bytes.Buffer) []Record {
	t.Helper()
	var records []Record
	lines := bufio.NewScanner(logged)
	for lines.Scan() {
		var levelOfTheLine struct {
			Level string `json:"level"`
		}
		require.NoError(t, json.Unmarshal(lines.Bytes(), &levelOfTheLine))
		if levelOfTheLine.Level != level.String() {
			continue
		}
		var record Record
		require.NoError(t, json.Unmarshal(lines.Bytes(), &record))
		records = append(records, record)
	}
	return records
}

func warningsIn(t *testing.T, logged *bytes.Buffer) []loggedWarning {
	t.Helper()
	return loggedRecordsAt[loggedWarning](t, slog.LevelWarn, logged)
}

func largestEvaluationOf(index int) Evaluation {
	return Evaluation{
		Key:            fmt.Sprintf("config-%d", index),
		ConfigType:     "string",
		DefaultValue:   ValueOf(largestValue, false, ""),
		RequestedType:  "string",
		EvaluatedValue: ValueOf(largestValue, false, ""),
		Reason:         "found-match",
	}
}

func largestContextOf(index int) Context {
	return Context{ID: fmt.Sprintf("%0256d", index), Kind: "user", Name: strings.Repeat("n", 256), Traits: largestTraits}
}

func TestAReportOfTheLargestEntriesTheQueuesHoldAtEventQueueLimit100000IsSentInAtMost10485760BytesKeepingEveryTrackedEvent(t *testing.T) {
	t.Parallel()
	server := startTelemetryServer(t)
	var logged bytes.Buffer
	collector := collectorAtEventQueueLimit100000ReportingTo(server, &logged)
	for index := range 1_000 {
		collector.RecordTrackedEvent(AdmitTrackedEvent(TrackCall{Name: fmt.Sprintf("checkout-%d", index), Details: largestDetails, HappenedAt: reportStartTime}))
	}
	for index := range 30_000 {
		collector.Record(largestEvaluationOf(index), largestContextOf(index))
	}
	for index := 30_000; index < 70_000; index++ {
		collector.Record(largestEvaluationOf(index), Context{})
	}

	outcome := collector.flush()

	require.Equal(t, reportSent, outcome.kind)
	body := server.onlyBodyReceived(t)
	require.LessOrEqual(t, len(body), 10_485_760)
	require.Greater(t, len(body), 10_000_000)
	sent := sentReportOf(t, body)
	require.Len(t, sent.DiscreteEvents.TrackedEvents, 1_000)
	require.Equal(t, json.RawMessage(`{"name":"checkout-999","details":{"note":"`+strings.Repeat("d", 1_013)+`"},"happenedAt":"2026-12-11T10:00:00.000Z"}`), sent.DiscreteEvents.TrackedEvents[999])
	require.Equal(t, []json.RawMessage{}, sent.DiscreteEvents.CapturedContexts)
	evaluationsSent := len(sent.AggregatedEvents.EvaluatedConfig)
	require.Positive(t, evaluationsSent)
	require.Equal(t, fmt.Sprintf("config-%d", evaluationsSent-1), sent.AggregatedEvents.EvaluatedConfig[evaluationsSent-1].Event.Key)
	require.Equal(t, largestValue, sent.AggregatedEvents.EvaluatedConfig[0].Event.EvaluatedValue.Value)
	require.Equal(t, 70_000-evaluationsSent, sent.DroppedEvents.EvaluatedConfig)
	require.Equal(t, 30_000, sent.DroppedEvents.CapturedContexts)
	require.Equal(t, []loggedWarning{{
		Message:                     "The telemetry report reached the telemetry report size limit of 10485760 bytes; the evaluations and captured contexts that did not fit were not reported",
		EvaluationsNotReported:      70_000 - evaluationsSent,
		CapturedContextsNotReported: 30_000,
	}}, warningsIn(t, &logged))
}

func TestAnAggregatedEntryLeftOutWholeIsCountedByTheEvaluationsItStoodFor(t *testing.T) {
	t.Parallel()
	server := startTelemetryServer(t)
	var logged bytes.Buffer
	collector := collectorAtEventQueueLimit100000ReportingTo(server, &logged)
	repeatedEvaluation := largestEvaluationOf(1)
	lastEvaluation := largestEvaluationOf(1)
	lastEvaluation.Key = "config-last"
	evaluationWithAContext := largestEvaluationOf(1)
	evaluationWithAContext.Key = "config-a"
	for index := range 3_500 {
		collector.Record(largestEvaluationOf(index), Context{})
	}
	for range 5 {
		collector.Record(repeatedEvaluation, Context{})
	}
	collector.Record(lastEvaluation, Context{})
	collector.Record(lastEvaluation, Context{})
	collector.Record(evaluationWithAContext, Context{ID: "user-a", Kind: "user"})

	outcome := collector.flush()

	require.Equal(t, reportSent, outcome.kind)
	body := server.onlyBodyReceived(t)
	require.LessOrEqual(t, len(body), 10_485_760)
	sent := sentReportOf(t, body)
	keys := keysOf(sent.AggregatedEvents.EvaluatedConfig)
	require.NotContains(t, keys, "config-last")
	require.NotContains(t, keys, "config-a")
	require.Equal(t, 6, sent.AggregatedEvents.EvaluatedConfig[1].Count)
	require.Equal(t, 3_508-len(keys)-5, sent.DroppedEvents.EvaluatedConfig)
	require.Equal(t, 1, sent.DroppedEvents.CapturedContexts)
	require.Len(t, warningsIn(t, &logged), 1)
}

func TestAnInvalidContextSubmissionOverASizeLimitIsReportedInTheNextReportOnly(t *testing.T) {
	t.Parallel()
	server := startTelemetryServer(t)
	var logged bytes.Buffer
	collector := collectorAtEventQueueLimit100000ReportingTo(server, &logged)
	collector.Record(largestEvaluationOf(1), Context{ID: strings.Repeat("i", 257), Kind: "user"})
	collector.flush()
	firstReport := sentReportOf(t, server.onlyBodyReceived(t))

	collector.Record(largestEvaluationOf(2), Context{ID: "42", Kind: "user"})
	collector.flush()
	secondReport := sentReportOf(t, server.onlyBodyReceived(t))

	require.Len(t, firstReport.AggregatedEvents.InvalidContext, 1)
	var invalidContextEntry sentInvalidContextEntry
	require.NoError(t, json.Unmarshal(firstReport.AggregatedEvents.InvalidContext[0], &invalidContextEntry))
	require.Equal(t, 1, invalidContextEntry.Count)
	require.Equal(t, "identifier-too-long", invalidContextEntry.Event.Reason)
	require.Equal(t, []json.RawMessage{}, secondReport.AggregatedEvents.InvalidContext)
	require.Equal(t, []json.RawMessage{json.RawMessage(`{"id":"42","kind":"user"}`)}, secondReport.DiscreteEvents.CapturedContexts)
}

func TestTheDebugRecordOfASentReportCountsTheEntriesTheBodyHeldWhenTheBoundLeavesEntriesOut(t *testing.T) {
	t.Parallel()
	server := startTelemetryServer(t)
	var logged bytes.Buffer
	collector := collectorAtEventQueueLimit100000ReportingTo(server, &logged)
	collector.Record(largestEvaluationOf(0), Context{ID: "user-a", Kind: "user"})
	for index := 1; index < 3_500; index++ {
		collector.Record(largestEvaluationOf(index), Context{})
	}

	collector.flush()

	sent := sentReportOf(t, server.onlyBodyReceived(t))
	require.Less(t, len(sent.AggregatedEvents.EvaluatedConfig), 3_500)
	require.Equal(t, []loggedSentReport{{
		Message:     "Sent a telemetry report",
		Evaluations: len(sent.AggregatedEvents.EvaluatedConfig),
		Contexts:    0,
	}}, loggedRecordsAt[loggedSentReport](t, slog.LevelDebug, &logged))
}

func TestTheDebugRecordOfASentReportCountsEveryEntryCollectedWhenTheReportIsWhole(t *testing.T) {
	t.Parallel()
	server := startTelemetryServer(t)
	var logged bytes.Buffer
	collector := collectorAtEventQueueLimit100000ReportingTo(server, &logged)
	collector.Record(largestEvaluationOf(1), Context{ID: "user-a", Kind: "user"})
	collector.Record(largestEvaluationOf(2), Context{ID: "user-b", Kind: "user"})
	collector.Record(largestEvaluationOf(2), Context{ID: "user-b", Kind: "user"})
	collector.RecordInvalidContext("Tenant")
	collector.RecordTrackedEvent(AdmitTrackedEvent(TrackCall{Name: "checkout-completed", HappenedAt: reportStartTime}))

	collector.flush()

	require.Equal(t, []loggedSentReport{{
		Message:         "Sent a telemetry report",
		Evaluations:     2,
		Contexts:        2,
		InvalidContexts: 1,
		TrackedEvents:   1,
	}}, loggedRecordsAt[loggedSentReport](t, slog.LevelDebug, &logged))
}
