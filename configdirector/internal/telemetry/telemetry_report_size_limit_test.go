package telemetry

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ConfigDirector/go-sdks/configdirector/internal/transport"
	"github.com/stretchr/testify/require"
)

var (
	reportStartTime = time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	reportEndTime   = time.Date(2026, 12, 11, 10, 0, 30, 0, time.UTC)
)

var invalidContextSubmission = invalidContextBatch{
	startTime: reportStartTime,
	endTime:   reportEndTime,
	entries:   []invalidContextEntry{{count: 3, reason: "invalid-context-kind", contextKindSample: "Tenant", sampled: true}},
}

var trackedEvent = wireTrackedEvent{Name: "checkout-completed", HappenedAt: wireTime(time.Date(2026, 12, 11, 10, 0, 5, 0, time.UTC))}

type sentReport struct {
	ServerSDKKey   string `json:"serverSdkKey"`
	DiscreteEvents struct {
		CapturedContexts []json.RawMessage `json:"capturedContexts"`
		TrackedEvents    []json.RawMessage `json:"trackedEvents"`
	} `json:"discreteEvents"`
	AggregatedEvents struct {
		EvaluatedConfig []sentEvaluation  `json:"evaluatedConfig"`
		InvalidContext  []json.RawMessage `json:"invalidContext"`
	} `json:"aggregatedEvents"`
	DroppedEvents struct {
		EvaluatedConfig  int `json:"evaluatedConfig"`
		CapturedContexts int `json:"capturedContexts"`
	} `json:"droppedEvents"`
}

type sentEvaluation struct {
	Count int `json:"count"`
	Event struct {
		Key            string `json:"key"`
		EvaluatedValue struct {
			Value string `json:"value"`
		} `json:"evaluatedValue"`
	} `json:"event"`
}

func evaluationOf(key string, count int) aggregatedEvent {
	return aggregatedEvent{
		count: count,
		event: evaluatedConfigEvent{evaluation: Evaluation{
			Key:            key,
			ConfigType:     "string",
			DefaultValue:   ValueOf(strings.Repeat("あ", 500), false, ""),
			RequestedType:  "string",
			EvaluatedValue: ValueOf(strings.Repeat("い", 500), false, ""),
			Reason:         "found-match",
		}},
	}
}

func evaluationsOf(entries int) []aggregatedEvent {
	evaluations := make([]aggregatedEvent, entries)
	for index := range entries {
		evaluations[index] = evaluationOf(fmt.Sprintf("config-%04d", index), 1)
	}
	return evaluations
}

func capturedContextOf(id string) Context {
	return Context{ID: id, Kind: "user", Traits: map[string]any{"plan": "pro"}}
}

func reportOf(evaluations []aggregatedEvent, capturedContexts []Context) eventReport {
	return eventReport{
		startTime:          reportStartTime,
		endTime:            reportEndTime,
		evaluations:        evaluations,
		droppedEvaluations: 7,
		contexts:           capturedContexts,
		droppedContexts:    2,
		invalidContexts:    invalidContextSubmission,
		trackedEvents:      []wireTrackedEvent{trackedEvent},
	}
}

func metaContextNamingApp(appName string) transport.MetaContext {
	return transport.MetaContext{SDKName: "tests", SDKVersion: "1.0.0", AppName: appName}
}

func wholeReportBytesOf(t *testing.T, report eventReport, metaContext transport.MetaContext) int {
	t.Helper()
	boundedReport, err := boundTelemetryReport(report, "sdk-key", metaContext)
	require.NoError(t, err)
	require.False(t, boundedReport.leftEntriesOut())
	return len(boundedReport.body)
}

func metaContextFillingTheReportTo(t *testing.T, bytes int, report eventReport) transport.MetaContext {
	t.Helper()
	padding := bytes - wholeReportBytesOf(t, report, metaContextNamingApp("a"))
	return metaContextNamingApp("a" + strings.Repeat("a", padding))
}

func sentReportOf(t *testing.T, body []byte) sentReport {
	t.Helper()
	var sent sentReport
	require.NoError(t, json.Unmarshal(body, &sent))
	return sent
}

func keysOf(evaluations []sentEvaluation) []string {
	keys := make([]string, len(evaluations))
	for index, evaluation := range evaluations {
		keys[index] = evaluation.Event.Key
	}
	return keys
}

func TestAReportUnderTheLimitIsWrittenAsBeforeAndLeavesNothingOut(t *testing.T) {
	t.Parallel()
	report := reportOf(
		[]aggregatedEvent{{count: 2, event: evaluatedConfigEvent{contextID: "user-a", contextKind: "user", evaluation: Evaluation{
			Key:              "greeting",
			ConfigType:       "string",
			DefaultValue:     ValueOf("Hi", false, ""),
			RequestedType:    "string",
			EvaluatedValue:   ValueOf("Tom & Jerry <3", false, "value-1"),
			EvaluatedValueID: "value-1",
			Reason:           "found-match",
			RuleID:           "rule-1",
		}}}},
		[]Context{{ID: "user-a", Kind: "user", Name: "Ada", Traits: map[string]any{"plan": "pro"}}},
	)

	boundedReport, err := boundTelemetryReport(report, "sdk-key", metaContextNamingApp(""))

	require.NoError(t, err)
	require.Equal(t, `{"serverSdkKey":"sdk-key","metaContext":{"sdkName":"tests","sdkVersion":"1.0.0"},`+
		`"discreteEvents":{"capturedContexts":[{"id":"user-a","kind":"user","name":"Ada","traits":{"plan":"pro"}}],`+
		`"trackedEvents":[{"name":"checkout-completed","happenedAt":"2026-12-11T10:00:05.000Z"}]},`+
		`"aggregatedEvents":{"evaluatedConfig":[{"startTime":"2026-12-11T10:00:00.000Z","endTime":"2026-12-11T10:00:30.000Z","count":2,`+
		`"event":{"contextId":"user-a","contextKind":"user","key":"greeting","type":"string","defaultValue":{"value":"Hi"},`+
		`"requestedType":"string","evaluatedValue":{"value":"Tom & Jerry <3"},"evaluatedValueId":"value-1","usedDefault":false,`+
		`"evaluationReason":"found-match","ruleId":"rule-1"}}],`+
		`"invalidContext":[{"startTime":"2026-12-11T10:00:00.000Z","endTime":"2026-12-11T10:00:30.000Z","count":3,`+
		`"event":{"reason":"invalid-context-kind","kindSample":"Tenant"}}]},`+
		`"droppedEvents":{"evaluatedConfig":7,"capturedContexts":2}}`, string(boundedReport.body))
	require.False(t, boundedReport.leftEntriesOut())
}

func TestAReportOfExactlyTheTelemetryReportSizeLimitIsSentWhole(t *testing.T) {
	t.Parallel()
	report := reportOf(evaluationsOf(2_800), []Context{capturedContextOf("user-a"), capturedContextOf("user-b")})
	metaContext := metaContextFillingTheReportTo(t, 10_485_760, report)

	boundedReport, err := boundTelemetryReport(report, "sdk-key", metaContext)

	require.NoError(t, err)
	require.False(t, boundedReport.leftEntriesOut())
	require.Len(t, boundedReport.body, 10_485_760)
}

func TestAReportOneByteOverTheLimitLeavesTheLastCapturedContextOutAndCountsIt(t *testing.T) {
	t.Parallel()
	report := reportOf(evaluationsOf(2_800), []Context{capturedContextOf("user-a"), capturedContextOf("user-b")})
	metaContext := metaContextFillingTheReportTo(t, 10_485_761, report)

	boundedReport, err := boundTelemetryReport(report, "sdk-key", metaContext)

	require.NoError(t, err)
	require.Equal(t, 0, boundedReport.evaluationsLeftOut)
	require.Equal(t, 1, boundedReport.capturedContextsLeftOut)
	require.LessOrEqual(t, len(boundedReport.body), 10_485_760)
	sent := sentReportOf(t, boundedReport.body)
	require.Equal(t, []json.RawMessage{json.RawMessage(`{"id":"user-a","kind":"user","traits":{"plan":"pro"}}`)}, sent.DiscreteEvents.CapturedContexts)
	require.Len(t, sent.AggregatedEvents.EvaluatedConfig, 2_800)
	require.Equal(t, 7, sent.DroppedEvents.EvaluatedConfig)
	require.Equal(t, 3, sent.DroppedEvents.CapturedContexts)
}

func TestAReportPastTheLimitKeepsTheTrackedEventsTheInvalidContextSubmissionsAndTheFirstEvaluationsAndLeavesEveryCapturedContextOut(t *testing.T) {
	t.Parallel()
	evaluations := evaluationsOf(3_800)
	for index := range evaluations {
		evaluations[index].count = 1_000 + index
	}
	reportKeepingTheFirst2800Evaluations := reportOf(evaluations[:2_800], nil)
	reportKeepingTheFirst2800Evaluations.droppedEvaluations = 4_299_507
	reportKeepingTheFirst2800Evaluations.droppedContexts = 4
	metaContext := metaContextFillingTheReportTo(t, 10_485_760, reportKeepingTheFirst2800Evaluations)
	report := reportOf(evaluations, []Context{capturedContextOf("user-a"), capturedContextOf("user-b")})

	boundedReport, err := boundTelemetryReport(report, "sdk-key", metaContext)

	require.NoError(t, err)
	require.Equal(t, 4_299_500, boundedReport.evaluationsLeftOut)
	require.Equal(t, 2, boundedReport.capturedContextsLeftOut)
	require.Len(t, boundedReport.body, 10_485_760)
	sent := sentReportOf(t, boundedReport.body)
	require.Len(t, sent.AggregatedEvents.EvaluatedConfig, 2_800)
	require.Equal(t, "config-0000", sent.AggregatedEvents.EvaluatedConfig[0].Event.Key)
	require.Equal(t, 1_000, sent.AggregatedEvents.EvaluatedConfig[0].Count)
	require.Equal(t, "config-2799", sent.AggregatedEvents.EvaluatedConfig[2_799].Event.Key)
	require.Equal(t, 3_799, sent.AggregatedEvents.EvaluatedConfig[2_799].Count)
	require.Equal(t, []json.RawMessage{json.RawMessage(`{"name":"checkout-completed","happenedAt":"2026-12-11T10:00:05.000Z"}`)}, sent.DiscreteEvents.TrackedEvents)
	require.Equal(t, []json.RawMessage{json.RawMessage(`{"startTime":"2026-12-11T10:00:00.000Z","endTime":"2026-12-11T10:00:30.000Z","count":3,"event":{"reason":"invalid-context-kind","kindSample":"Tenant"}}`)}, sent.AggregatedEvents.InvalidContext)
	require.Equal(t, []json.RawMessage{}, sent.DiscreteEvents.CapturedContexts)
	require.Equal(t, 4_299_507, sent.DroppedEvents.EvaluatedConfig)
	require.Equal(t, 4, sent.DroppedEvents.CapturedContexts)
	require.Equal(t, "sdk-key", sent.ServerSDKKey)
}

func TestTheNextEvaluationIsKeptWhenItTakesExactlyTheRoomLeft(t *testing.T) {
	t.Parallel()
	evaluations := evaluationsOf(2_800)
	lastEvaluation := evaluationOf("config-last", 1)
	bytesOfTheLastEvaluation := len(`,`) + wholeReportBytesOf(t, reportOf([]aggregatedEvent{lastEvaluation}, nil), metaContextNamingApp("a")) - wholeReportBytesOf(t, reportOf(nil, nil), metaContextNamingApp("a"))
	metaContext := metaContextFillingTheReportTo(t, 10_485_760-bytesOfTheLastEvaluation, reportOf(evaluations, nil))
	report := reportOf(append(evaluations, lastEvaluation), []Context{capturedContextOf("user-a")})

	boundedReport, err := boundTelemetryReport(report, "sdk-key", metaContext)

	require.NoError(t, err)
	require.Equal(t, 0, boundedReport.evaluationsLeftOut)
	require.Equal(t, 1, boundedReport.capturedContextsLeftOut)
	require.Len(t, boundedReport.body, 10_485_760)
	require.Len(t, sentReportOf(t, boundedReport.body).AggregatedEvents.EvaluatedConfig, 2_801)
}

func TestAnEvaluationIsLeftOutWhenTheDroppedCountItWouldLeaveGrowsByADigitPastTheLimit(t *testing.T) {
	t.Parallel()
	evaluations := evaluationsOf(2_800)
	reportKeepingAllButTheLast := reportOf(evaluations[:2_799], nil)
	reportKeepingAllButTheLast.droppedEvaluations = 10
	metaContext := metaContextFillingTheReportTo(t, 10_485_761, reportKeepingAllButTheLast)
	report := reportOf(evaluations, nil)
	report.droppedEvaluations = 9

	boundedReport, err := boundTelemetryReport(report, "sdk-key", metaContext)

	require.NoError(t, err)
	require.Equal(t, 2, boundedReport.evaluationsLeftOut)
	require.LessOrEqual(t, len(boundedReport.body), 10_485_760)
	sent := sentReportOf(t, boundedReport.body)
	require.Len(t, sent.AggregatedEvents.EvaluatedConfig, 2_798)
	require.Equal(t, 11, sent.DroppedEvents.EvaluatedConfig)
}

func TestACapturedContextIsLeftOutWhenTheDroppedCountItWouldLeaveGrowsByADigitPastTheLimit(t *testing.T) {
	t.Parallel()
	reportKeepingTheFirstContext := reportOf(evaluationsOf(2_800), []Context{capturedContextOf("user-a")})
	reportKeepingTheFirstContext.droppedContexts = 10
	metaContext := metaContextFillingTheReportTo(t, 10_485_761, reportKeepingTheFirstContext)
	report := reportOf(evaluationsOf(2_800), []Context{capturedContextOf("user-a"), capturedContextOf("user-b")})
	report.droppedContexts = 9

	boundedReport, err := boundTelemetryReport(report, "sdk-key", metaContext)

	require.NoError(t, err)
	require.Equal(t, 0, boundedReport.evaluationsLeftOut)
	require.Equal(t, 2, boundedReport.capturedContextsLeftOut)
	require.LessOrEqual(t, len(boundedReport.body), 10_485_760)
	sent := sentReportOf(t, boundedReport.body)
	require.Equal(t, []json.RawMessage{}, sent.DiscreteEvents.CapturedContexts)
	require.Equal(t, 11, sent.DroppedEvents.CapturedContexts)
}
