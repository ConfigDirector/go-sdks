// Package telemetry reports the configs a client evaluated, and the contexts it evaluated them
// for, to the ConfigDirector SDK server in batches.
package telemetry

import (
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
// dropped, counted in that report and named in one warning. A refusal of a report as too large
// discards that report with a warning. Any other fatal
// refusal from the SDK server, a 4xx other than 429, stops collection for good with one error log;
// invalid context submissions made after that are still held, within the same bound, so that each
// distinct context kind is logged at most once more, and are never sent.
type Collector struct {
	reporter        *httpReporter
	evaluations     *eventQueue
	contexts        *contextRegistry
	invalidContexts *invalidContextSubmissions
	trackedEvents   *trackedEventQueue
	flushInterval   time.Duration

	collecting atomic.Bool
	closing    chan struct{}
	done       chan struct{}
	closeOnce  sync.Once
}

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
		closing:         make(chan struct{}),
		done:            make(chan struct{}),
	}
	collector.collecting.Store(true)
	return collector
}

// Record queues one evaluation, and captures context when it has an ID, is not anonymous and is
// within the context size limits; a context over one of them is counted as an invalid context
// submission instead, and the evaluation still names it. It is on the client's reading path, and
// measuring the context's traits as JSON is the only appreciable work it does; the digests a
// report needs are computed when it is sent.
func (collector *Collector) Record(evaluation Evaluation, context Context) {
	if !collector.collecting.Load() {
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
	if !collector.collecting.Load() {
		return
	}

	for _, warning := range collector.trackedEvents.add(admission) {
		collector.reporter.options.Logger.Warn(string(warning) + furtherTrackedEventsAreNotLogged)
	}
}

// Close stops collecting and sends what was collected. It returns once that report is sent or
// has failed, or after 5 seconds when a report already in flight holds it up; the reporting
// goroutine then finishes in the background and ends with that report. Calling Close again
// returns at once or waits out the same deadline.
func (collector *Collector) Close() {
	collector.closeOnce.Do(func() {
		collector.collecting.Store(false)
		close(collector.closing)
	})

	timer := time.NewTimer(closeTimeout)
	defer timer.Stop()
	select {
	case <-collector.done:
	case <-timer.C:
		collector.reporter.options.Logger.Warn("Closing the client did not wait for the last telemetry report; it finishes in the background", slog.Duration("closeTimeout", closeTimeout))
	}
}

func (collector *Collector) run() {
	defer close(collector.done)

	delay := initialFlushDelay
	for {
		timer := time.NewTimer(delay)
		select {
		case <-timer.C:
			if collector.flush() == reportRefusedForGood {
				collector.stopCollecting()
				return
			}
			delay = collector.flushInterval
		case <-collector.closing:
			timer.Stop()
			collector.flush()
			return
		}
	}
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
		return reportSkippedEmpty
	}
	return collector.reporter.send(report)
}

func (collector *Collector) stopCollecting() {
	collector.collecting.Store(false)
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
