package telemetry

import (
	"encoding/json"
	"strconv"

	"github.com/ConfigDirector/go-sdks/configdirector/internal/transport"
)

const (
	telemetryReportSizeLimitBytes = 10_485_760
	entrySeparatorBytes           = len(",")
)

type boundedTelemetryReport struct {
	body                    []byte
	evaluationEntriesHeld   int
	capturedContextsHeld    int
	evaluationsLeftOut      int
	capturedContextsLeftOut int
}

func (boundedReport boundedTelemetryReport) leftEntriesOut() bool {
	return boundedReport.evaluationsLeftOut > 0 || boundedReport.capturedContextsLeftOut > 0
}

type fittingPrefix struct {
	entries []json.RawMessage
	bytes   int
}

func noEntriesFitting() fittingPrefix {
	return fittingPrefix{entries: []json.RawMessage{}}
}

func boundTelemetryReport(report eventReport, serverSDKKey string, metaContext transport.MetaContext) (boundedTelemetryReport, error) {
	droppedByTheQueues := wireDroppedEvents{EvaluatedConfig: report.droppedEvaluations, CapturedContexts: report.droppedContexts}
	jsonWithoutEntries, err := transport.JSONWithoutHTMLEscaping(report.wireHolding(serverSDKKey, metaContext, []json.RawMessage{}, []json.RawMessage{}, droppedByTheQueues))
	if err != nil {
		return boundedTelemetryReport{}, err
	}
	bytesAroundTheCounts := len(jsonWithoutEntries) - digitsOf(report.droppedEvaluations) - digitsOf(report.droppedContexts)

	evaluationsFitting, err := longestPrefixFitting(report.evaluations, report.evaluationJSONOf, evaluationsStoodForBy, func(evaluationsLeftOut int) int {
		return bytesAroundTheCounts + digitsOf(report.droppedEvaluations+evaluationsLeftOut) + digitsOf(report.droppedContexts+len(report.contexts))
	})
	if err != nil {
		return boundedTelemetryReport{}, err
	}
	evaluationsLeftOut := totalStoodForBy(report.evaluations[len(evaluationsFitting.entries):], evaluationsStoodForBy)
	capturedContextsFitting := noEntriesFitting()
	if evaluationsLeftOut == 0 {
		capturedContextsFitting, err = longestPrefixFitting(report.contexts, Context.wireJSON, capturedContextsStoodForBy, func(capturedContextsLeftOut int) int {
			return bytesAroundTheCounts + digitsOf(report.droppedEvaluations) + digitsOf(report.droppedContexts+capturedContextsLeftOut) + evaluationsFitting.bytes
		})
		if err != nil {
			return boundedTelemetryReport{}, err
		}
	}
	capturedContextsLeftOut := len(report.contexts) - len(capturedContextsFitting.entries)

	body, err := transport.JSONWithoutHTMLEscaping(report.wireHolding(
		serverSDKKey,
		metaContext,
		evaluationsFitting.entries,
		capturedContextsFitting.entries,
		wireDroppedEvents{EvaluatedConfig: report.droppedEvaluations + evaluationsLeftOut, CapturedContexts: report.droppedContexts + capturedContextsLeftOut},
	))
	if err != nil {
		return boundedTelemetryReport{}, err
	}
	return boundedTelemetryReport{
		body:                    body,
		evaluationEntriesHeld:   len(evaluationsFitting.entries),
		capturedContextsHeld:    len(capturedContextsFitting.entries),
		evaluationsLeftOut:      evaluationsLeftOut,
		capturedContextsLeftOut: capturedContextsLeftOut,
	}, nil
}

func longestPrefixFitting[Entry any](entries []Entry, jsonOf func(Entry) ([]byte, error), eventsStoodForBy func(Entry) int, bytesAroundThePrefix func(stoodForByTheRest int) int) (fittingPrefix, error) {
	prefix := noEntriesFitting()
	stoodForByTheRest := totalStoodForBy(entries, eventsStoodForBy)
	for _, entry := range entries {
		entryJSON, err := jsonOf(entry)
		if err != nil {
			return fittingPrefix{}, err
		}
		separatorBytes := 0
		if len(prefix.entries) > 0 {
			separatorBytes = entrySeparatorBytes
		}
		entryBytes := separatorBytes + len(entryJSON)
		stoodForByTheRestIfKept := stoodForByTheRest - eventsStoodForBy(entry)
		if bytesAroundThePrefix(stoodForByTheRestIfKept)+prefix.bytes+entryBytes > telemetryReportSizeLimitBytes {
			break
		}
		prefix.entries = append(prefix.entries, entryJSON)
		prefix.bytes += entryBytes
		stoodForByTheRest = stoodForByTheRestIfKept
	}
	return prefix, nil
}

func totalStoodForBy[Entry any](entries []Entry, eventsStoodForBy func(Entry) int) int {
	total := 0
	for _, entry := range entries {
		total += eventsStoodForBy(entry)
	}
	return total
}

func evaluationsStoodForBy(aggregated aggregatedEvent) int {
	return aggregated.count
}

func capturedContextsStoodForBy(Context) int {
	return 1
}

func digitsOf(count int) int {
	return len(strconv.Itoa(count))
}
