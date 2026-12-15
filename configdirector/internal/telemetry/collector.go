// Package telemetry reports the configs a client evaluated, and the contexts it evaluated them
// for, to the ConfigDirector SDK server in batches.
package telemetry

import (
	"fmt"
	"log/slog"
	"maps"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ConfigDirector/go-sdks/configdirector/internal/transport"
)

const (
	initialFlushDelay     = 5 * time.Second
	closeTimeout          = 5 * time.Second
	evaluationShareTenths = 7

	furtherTrackedEventsAreNotLogged = "; further tracked events like it are not logged until the next telemetry batch is sent"
)

// Options configure a Collector. The client validates and defaults them before handing them
// over, so every field is set.
type Options struct {
	// Transport is how the SDK server is reached: SDK key, base URL, meta context, HTTP client
	// and logger.
	Transport transport.Options

	// EventQueueLimit is how many entries, evaluations and distinct contexts together, are held
	// between reports.
	EventQueueLimit int

	// FlushInterval is how long the collector waits between reports after the first.
	FlushInterval time.Duration
}

// Collector collects evaluations, the contexts they were made for, the invalid contexts that were
// ignored and tracked events, and reports them on a schedule: a first report 5 seconds after Start,
// then one every flush interval, and a last one on Close. Nothing is sent when nothing was collected.
//
// The queue is the buffer for evaluations and contexts: EventQueueLimit entries, split 70%
// evaluations and 30% distinct contexts, freed by every report. When a share is full the oldest
// entry is dropped and counted in the next report. Invalid context submissions are held as at
// most DistinctContextKindSampleLimit context kind samples with their counts plus one count for
// the rest and one for each context size limit, freed by every report too. Tracked events are held
// apart from those, at most 1,000 between reports, each already written out with its details of
// at most 1 KB, and freed by every report. A report is at most 10,485,760 bytes: it holds the
// tracked events first, then the evaluations, then the captured contexts, and what does not fit is
// dropped, counted in that report and named in one warning. A 413 answer, a report too large,
// discards that report with a warning. A report the SDK server rejects, with any other 4xx than
// 429, pauses telemetry on the rejection schedule, counted by the reports rejected in a row and
// started over once a report is accepted: the collector logs one warning naming the pause,
// discards what it holds, collects and sends nothing for the pause, then collects again and
// reports after the flush interval. A report rejected once Close was called logs a warning naming
// the rejection and begins no pause. Invalid context submissions made during a pause are still
// held, within the same bound, so that each distinct context kind is logged once for the pause,
// and are discarded when it ends.
type Collector struct {
	reporter        *httpReporter
	evaluations     *eventQueue
	contexts        *contextRegistry
	invalidContexts *invalidContextSubmissions
	trackedEvents   *trackedEventQueue
	flushInterval   time.Duration
	randomFraction  func() float64
	logger          *slog.Logger

	collectionState atomic.Int32
	closing         chan struct{}
	done            chan struct{}
	closeOnce       sync.Once
}

type collectionState int32

const (
	collectionCollecting collectionState = iota
	collectionPausedAfterARejectedReport
	collectionEnded
)

// Start creates a Collector and starts its reporting goroutine.
func Start(options Options) *Collector {
	collector := newCollector(options)
	go collector.run()
	return collector
}

func newCollector(options Options) *Collector {
	evaluationLimit := options.EventQueueLimit * evaluationShareTenths / 10
	collector := &Collector{
		reporter:        newHTTPReporter(options.Transport),
		evaluations:     newEventQueue(evaluationLimit),
		contexts:        newContextRegistry(options.EventQueueLimit - evaluationLimit),
		invalidContexts: newInvalidContextSubmissions(),
		trackedEvents:   newTrackedEventQueue(),
		flushInterval:   options.FlushInterval,
		randomFraction:  transport.RandomFraction,
		logger:          options.Transport.Logger,
		closing:         make(chan struct{}),
		done:            make(chan struct{}),
	}
	collector.collectionState.Store(int32(collectionCollecting))
	return collector
}

// Record queues one evaluation, and captures context when it has an ID, is not anonymous and is
// within the context size limits; a context over one of them is counted as an invalid context
// submission instead, and the evaluation still names it. It is on the client's reading path, and
// measuring the context's traits as JSON is the only appreciable work it does; the digests a
// report needs are computed when it is sent.
func (collector *Collector) Record(evaluation Evaluation, context Context) {
	if !collector.isCollecting() {
		return
	}

	now := time.Now()
	event := evaluatedConfigEvent{evaluation: evaluation}
	if context.identified() {
		event.contextID = context.ID
		event.contextKind = context.Kind
		collector.capture(context, now)
	}
	collector.evaluations.push(event, now)
}

func (collector *Collector) capture(context Context, now time.Time) {
	if sizeLimitReason, overASizeLimit := firstSizeLimitPassedBy(context); overASizeLimit {
		collector.invalidContexts.recordOverSizeLimit(sizeLimitReason, now)
		return
	}

	context.Traits = maps.Clone(context.Traits)
	collector.contexts.add(context)
}

// RecordInvalidContext counts one evaluation that was supplied a context with an invalid
// context kind, of which contextKindSample is the kind cut to 128 characters, and says whether
// the client should log it: each distinct sample once per report, then once that further
// context kinds go unnamed.
func (collector *Collector) RecordInvalidContext(contextKindSample string) InvalidContextRecording {
	return collector.invalidContexts.record(contextKindSample, time.Now())
}

// RecordTrackedEvent queues what a Track call was admitted as, for the next report.
func (collector *Collector) RecordTrackedEvent(admission TrackedEventAdmission) {
	if !collector.isCollecting() {
		return
	}

	for _, warning := range collector.trackedEvents.add(admission) {
		collector.logger.Warn(string(warning) + furtherTrackedEventsAreNotLogged)
	}
}

// Close stops collecting and sends what was collected, or nothing during a pause after a
// rejected report. It returns once that report is sent or has failed, or after 5 seconds when a
// report already in flight holds it up; the reporting goroutine then finishes in the background
// and ends with that report. Calling Close again returns at once or waits out the same deadline.
func (collector *Collector) Close() {
	collector.closeOnce.Do(func() {
		collector.collectionState.Store(int32(collectionEnded))
		close(collector.closing)
	})

	timer := time.NewTimer(closeTimeout)
	defer timer.Stop()
	select {
	case <-collector.done:
	case <-timer.C:
		collector.logger.Warn("Closing the client did not wait for the last telemetry report; it finishes in the background", slog.Duration("closeTimeout", closeTimeout))
	}
}

func (collector *Collector) isCollecting() bool {
	return collectionState(collector.collectionState.Load()) == collectionCollecting
}

func (collector *Collector) run() {
	defer close(collector.done)

	delay := initialFlushDelay
	rejectedReportsInARow := 0
	for {
		closeCalledDuringTheWait := !collector.waitFor(delay)
		outcome := outcomeOfAFlush(collector.flush(), collector.closed())
		delay = collector.flushInterval
		switch outcome.kind {
		case flushAccepted:
			rejectedReportsInARow = 0
		case flushNotAccepted:
		case flushRejected:
			pause := transport.TelemetryPauseAfterARejectedReport(rejectedReportsInARow, collector.randomFraction())
			rejectedReportsInARow = pause.RejectedReportsInARow
			collector.pauseAfterARejectedReport(outcome.rejectionInWords, pause.Pause)
			if !collector.waitFor(pause.Pause) {
				collector.discardHeldTelemetry()
				return
			}
			collector.collectAgainAfterThePause()
		case flushRejectedAfterClose:
			collector.logger.Warn(fmt.Sprintf("A telemetry report was rejected with %s.", outcome.rejectionInWords))
		case flushURLUnusable:
			collector.endCollection()
			return
		}
		if closeCalledDuringTheWait {
			return
		}
	}
}

type flushOutcomeKind int

const (
	flushAccepted flushOutcomeKind = iota
	flushNotAccepted
	flushRejected
	flushRejectedAfterClose
	flushURLUnusable
)

type flushOutcome struct {
	kind             flushOutcomeKind
	rejectionInWords string
}

func outcomeOfAFlush(report reportOutcome, closed bool) flushOutcome {
	switch report.kind {
	case reportSent:
		return flushOutcome{kind: flushAccepted}
	case reportRejected:
		return outcomeOfARejectedFlush(report.rejectionInWords, closed)
	case reportURLUnusable:
		return flushOutcome{kind: flushURLUnusable}
	case reportSkippedEmpty, reportFailed:
	}
	return flushOutcome{kind: flushNotAccepted}
}

func outcomeOfARejectedFlush(rejectionInWords string, closed bool) flushOutcome {
	if closed {
		return flushOutcome{kind: flushRejectedAfterClose, rejectionInWords: rejectionInWords}
	}
	return flushOutcome{kind: flushRejected, rejectionInWords: rejectionInWords}
}

func (collector *Collector) waitFor(delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-collector.closing:
		return false
	}
}

func (collector *Collector) closed() bool {
	select {
	case <-collector.closing:
		return true
	default:
		return false
	}
}

func (collector *Collector) pauseAfterARejectedReport(rejectionInWords string, pause time.Duration) {
	collector.collectionState.CompareAndSwap(int32(collectionCollecting), int32(collectionPausedAfterARejectedReport))
	collector.discardHeldTelemetry()
	collector.logger.Warn(fmt.Sprintf("A telemetry report was rejected with %s. Telemetry is paused for %s.", rejectionInWords, transport.WaitInWords(pause)))
}

func (collector *Collector) collectAgainAfterThePause() {
	collector.collectionState.CompareAndSwap(int32(collectionPausedAfterARejectedReport), int32(collectionCollecting))
	collector.discardHeldTelemetry()
}

func (collector *Collector) flush() reportOutcome {
	now := time.Now()
	batch := collector.evaluations.takeBatch(now)
	contexts, droppedContexts := collector.contexts.takeCaptured()
	report := eventReport{
		startTime:          batch.startTime,
		endTime:            batch.endTime,
		evaluations:        batch.aggregated(),
		droppedEvaluations: batch.dropped,
		contexts:           contexts,
		droppedContexts:    droppedContexts,
		invalidContexts:    collector.invalidContexts.takeBatch(now),
		trackedEvents:      collector.trackedEvents.takeBatch(),
	}
	if report.isEmpty() {
		return reportOutcome{kind: reportSkippedEmpty}
	}
	return collector.reporter.send(report)
}

func (collector *Collector) endCollection() {
	collector.collectionState.Store(int32(collectionEnded))
	collector.discardHeldTelemetry()
}

func (collector *Collector) discardHeldTelemetry() {
	collector.evaluations.clear()
	collector.contexts.clear()
	collector.invalidContexts.clear()
	collector.trackedEvents.clear()
}

// Discarding is the telemetry of a client that reports nothing, such as one built by package
// configdirectortest: it records nothing, sends nothing and starts no goroutine.
type Discarding struct{}

// Record discards the evaluation.
func (Discarding) Record(Evaluation, Context) {}

// RecordInvalidContext discards the submission. Nothing de-duplicates what is logged when
// nothing is reported, so every submission is one to log.
func (Discarding) RecordInvalidContext(string) InvalidContextRecording {
	return InvalidContextSampled
}

// Close does nothing.
func (Discarding) Close() {}
