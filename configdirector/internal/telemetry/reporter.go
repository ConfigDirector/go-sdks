package telemetry

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/ConfigDirector/go-sdks/configdirector/internal/transport"
)

const (
	telemetryPath  = "server/telemetry/v1"
	requestTimeout = 5 * time.Second
)

type eventReport struct {
	startTime          time.Time
	endTime            time.Time
	evaluations        []aggregatedEvent
	droppedEvaluations int
	contexts           []Context
	droppedContexts    int
	invalidContexts    invalidContextBatch
	trackedEvents      []wireTrackedEvent
}

func (report eventReport) isEmpty() bool {
	return len(report.evaluations) == 0 && len(report.contexts) == 0 && report.droppedEvaluations == 0 && report.droppedContexts == 0 && len(report.invalidContexts.entries) == 0 && len(report.trackedEvents) == 0
}

func (report eventReport) wireHolding(serverSDKKey string, metaContext transport.MetaContext, evaluations []json.RawMessage, capturedContexts []json.RawMessage, dropped wireDroppedEvents) wireReport {
	wire := wireReport{
		ServerSDKKey:   serverSDKKey,
		MetaContext:    metaContext,
		DiscreteEvents: wireDiscreteEvents{CapturedContexts: capturedContexts, TrackedEvents: report.trackedEvents},
		AggregatedEvents: wireAggregatedEvents{
			EvaluatedConfig: evaluations,
			InvalidContext:  make([]wireAggregatedInvalidContext, 0, len(report.invalidContexts.entries)),
		},
		DroppedEvents: dropped,
	}
	for _, entry := range report.invalidContexts.entries {
		wire.AggregatedEvents.InvalidContext = append(wire.AggregatedEvents.InvalidContext, wireAggregatedInvalidContext{
			StartTime: wireTime(report.invalidContexts.startTime),
			EndTime:   wireTime(report.invalidContexts.endTime),
			Count:     entry.count,
			Event:     entry.wire(),
		})
	}
	return wire
}

func (report eventReport) evaluationJSONOf(aggregated aggregatedEvent) ([]byte, error) {
	return transport.JSONWithoutHTMLEscaping(wireAggregatedEvent{
		StartTime: wireTime(report.startTime),
		EndTime:   wireTime(report.endTime),
		Count:     aggregated.count,
		Event:     aggregated.event.wire(),
	})
}

type wireReport struct {
	ServerSDKKey     string                `json:"serverSdkKey"`
	MetaContext      transport.MetaContext `json:"metaContext"`
	DiscreteEvents   wireDiscreteEvents    `json:"discreteEvents"`
	AggregatedEvents wireAggregatedEvents  `json:"aggregatedEvents"`
	DroppedEvents    wireDroppedEvents     `json:"droppedEvents"`
}

type wireDiscreteEvents struct {
	CapturedContexts []json.RawMessage  `json:"capturedContexts"`
	TrackedEvents    []wireTrackedEvent `json:"trackedEvents"`
}

type wireAggregatedEvents struct {
	EvaluatedConfig []json.RawMessage              `json:"evaluatedConfig"`
	InvalidContext  []wireAggregatedInvalidContext `json:"invalidContext"`
}

type wireDroppedEvents struct {
	EvaluatedConfig  int `json:"evaluatedConfig"`
	CapturedContexts int `json:"capturedContexts"`
}

type wireAggregatedEvent struct {
	StartTime wireTime                 `json:"startTime"`
	EndTime   wireTime                 `json:"endTime"`
	Count     int                      `json:"count"`
	Event     wireEvaluatedConfigEvent `json:"event"`
}

type wireAggregatedInvalidContext struct {
	StartTime wireTime                `json:"startTime"`
	EndTime   wireTime                `json:"endTime"`
	Count     int                     `json:"count"`
	Event     wireInvalidContextEvent `json:"event"`
}

type wireTime time.Time

// MarshalJSON writes the moment as RFC 3339 in UTC with milliseconds and a trailing Z, the
// spelling the other SDKs send and the SDK server parses.
func (moment wireTime) MarshalJSON() ([]byte, error) {
	return []byte(`"` + time.Time(moment).UTC().Format("2006-01-02T15:04:05.000Z") + `"`), nil
}

type reportOutcomeKind int

const (
	reportSkippedEmpty reportOutcomeKind = iota
	reportSent
	reportFailed
	reportRejected
	reportURLUnusable
)

type reportOutcome struct {
	kind             reportOutcomeKind
	rejectionInWords string
}

func outcomeOfStatus(status int) reportOutcome {
	switch {
	case status >= 200 && status < 300:
		return reportOutcome{kind: reportSent}
	case status == http.StatusRequestEntityTooLarge:
		return reportOutcome{kind: reportFailed}
	case transport.IsRejectionStatus(status):
		return reportOutcome{kind: reportRejected, rejectionInWords: fmt.Sprintf("status %d", status)}
	default:
		return reportOutcome{kind: reportFailed}
	}
}

type httpReporter struct {
	options     transport.Options
	endpoint    string
	endpointErr error
}

func newHTTPReporter(options transport.Options) *httpReporter {
	endpoint, err := transport.EndpointURL(options.BaseURL, telemetryPath)
	return &httpReporter{options: options, endpoint: endpoint, endpointErr: err}
}

func (reporter *httpReporter) send(report eventReport) reportOutcome {
	logger := reporter.options.Logger
	if reporter.endpointErr != nil {
		logger.Error("The telemetry URL is not usable; no telemetry is sent", slog.Any("cause", reporter.endpointErr))
		return reportOutcome{kind: reportURLUnusable}
	}

	boundedReport, status, err := reporter.post(report)
	if err != nil {
		logger.Warn("Sending the telemetry report failed; the events in it are discarded", slog.Any("cause", err))
		return reportOutcome{kind: reportFailed}
	}

	outcome := outcomeOfStatus(status)
	switch outcome.kind {
	case reportSent:
		logger.Debug("Sent a telemetry report", slog.Int("evaluations", boundedReport.evaluationEntriesHeld), slog.Int("contexts", boundedReport.capturedContextsHeld), slog.Int("invalidContexts", len(report.invalidContexts.entries)), slog.Int("trackedEvents", len(report.trackedEvents)))
	case reportFailed:
		logger.Warn("The SDK server answered the telemetry report with an error; the events in it are discarded", slog.Int("status", status))
	case reportRejected, reportSkippedEmpty, reportURLUnusable:
	}
	return outcome
}

func (reporter *httpReporter) post(report eventReport) (boundedTelemetryReport, int, error) {
	boundedReport, err := reporter.boundedReportOf(report)
	if err != nil {
		return boundedTelemetryReport{}, 0, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()
	status, err := reporter.options.PostJSON(ctx, reporter.endpoint, boundedReport.body)
	return boundedReport, status, err
}

func (reporter *httpReporter) boundedReportOf(report eventReport) (boundedTelemetryReport, error) {
	boundedReport, err := boundTelemetryReport(report, reporter.options.SDKKey, reporter.options.MetaContext)
	if err != nil {
		return boundedTelemetryReport{}, err
	}
	if boundedReport.leftEntriesOut() {
		reporter.options.Logger.Warn(
			fmt.Sprintf("The telemetry report reached the telemetry report size limit of %d bytes; the evaluations and captured contexts that did not fit were not reported", telemetryReportSizeLimitBytes),
			slog.Int("evaluationsNotReported", boundedReport.evaluationsLeftOut),
			slog.Int("capturedContextsNotReported", boundedReport.capturedContextsLeftOut),
		)
	}
	return boundedReport, nil
}
