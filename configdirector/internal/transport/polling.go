package transport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"
)

const pollingPath = "server/polling/v1"

var (
	errPollTimedOut        = errors.New("transport: no complete answer arrived within the request timeout")
	errResponseBodyTooLong = fmt.Errorf("transport: the response body is longer than %d bytes", maxResponseBodyBytes)
)

// Polling asks the SDK server for config state every polling interval and delivers the body of
// every answer that carries one. The first poll runs at once. Each poll echoes the timestamp of
// the last payload so the server can answer with a delta, or with a 204 when nothing changed. A
// poll that got no complete answer for a reason other than its own deadline, because the
// connection was refused, reset or closed, the host did not resolve, or the connection dropped
// while the body was being read, is sent once more right away; a second such failure is logged
// once at error level and the next interval is waited. An error status, a request that ran past
// its 30 second deadline and a body that is not JSON are logged at error level and not retried
// before the next interval. A 429 waits the longer of its Retry-After and the interval. A poll the
// SDK server rejects, with a 4xx status other than 429, waits the longer of the interval and the
// rejection schedule's wait: 1, 2, 4, 8, 16 and 32 minutes, then 60 minutes every time, counted by
// the rejections in a row and started over once a poll is accepted, each wait drawn between half
// its step and the whole step. The first rejection in a row is logged at error level and each
// later one at warn level. The transport stops for good, logging it once at error level, on an
// unusable URL.
type Polling struct {
	*shutdown

	options     Options
	interval    time.Duration
	deliver     func(data string)
	timing      timing
	endpoint    string
	endpointErr error
	sessionID   string
}

// OpenPolling sends the first poll at once and returns. interval is the polling interval the
// client has already validated. deliver is called on the transport's goroutine with the body of
// every answer that carries a payload, so one that blocks delays the polls after it.
func OpenPolling(options Options, interval time.Duration, deliver func(data string)) *Polling {
	return openPolling(options, interval, deliver, protocolTiming())
}

func openPolling(options Options, interval time.Duration, deliver func(data string), timing timing) *Polling {
	ctx, shutdown := newShutdown(timing.closeTimeout)
	polling := &Polling{
		shutdown:  shutdown,
		options:   options,
		interval:  interval,
		deliver:   deliver,
		timing:    timing,
		sessionID: newSessionID(),
	}
	polling.endpoint, polling.endpointErr = EndpointURL(options.BaseURL, pollingPath)
	go polling.run(ctx)
	return polling
}

func (polling *Polling) run(ctx context.Context) {
	defer polling.goroutineEnded()

	logger := polling.options.Logger
	lastUpdateTimestamp := ""
	retriedAtOnce := false
	rejectionsInARow := 0
	for {
		end := polling.pollOnce(ctx, lastUpdateTimestamp)
		lastUpdateTimestamp = end.lastUpdateTimestamp

		step := nextPollAfter(end, retriedAtOnce, rejectionsInARow, polling.interval, polling.timing.randomFraction())
		retriedAtOnce = step.kind == pollStepRetryAtOnce
		rejectionsInARow = step.rejectionsInARow
		switch step.kind {
		case pollStepStopClosed:
			return
		case pollStepStopURLUnusable:
			logger.Error("Polling has stopped and will not be retried", slog.Any("cause", end.err))
			return
		case pollStepRetryAtOnce:
			logger.Debug("The poll got no answer and is sent again at once", slog.Any("cause", end.err))
			continue
		case pollStepWaitAfterARejectionReportedInFull:
			logger.Error(rejectionLogMessage(end.status, step.delay), slog.Any("cause", end.err))
		case pollStepWaitAfterARejectionLoggedAsAWarning:
			logger.Warn(repeatedRejectionLogMessage(end.status, step.delay), slog.Any("cause", end.err))
		case pollStepWaitAfterFailure:
			logger.Error("The poll failed", slog.Any("cause", end.err), slog.Duration("nextPollIn", step.delay))
		case pollStepWaitForTheNext:
			logger.Debug("The poll is done", slog.Duration("nextPollIn", step.delay))
		}
		if !polling.timing.wait(ctx, step.delay) {
			return
		}
	}
}

type pollEndKind int

const (
	pollEndClosed pollEndKind = iota
	pollEndURLUnusable
	pollEndNetworkFailure
	pollEndTimedOut
	pollEndErrorStatus
	pollEndUnparsable
	pollEndUnchanged
	pollEndDelivered
)

type pollEnd struct {
	kind                    pollEndKind
	status                  int
	err                     error
	delayNamedByServer      time.Duration
	delayNamedByServerKnown bool
	lastUpdateTimestamp     string
}

type pollStepKind int

const (
	pollStepStopClosed pollStepKind = iota
	pollStepStopURLUnusable
	pollStepRetryAtOnce
	pollStepWaitAfterFailure
	pollStepWaitAfterARejectionReportedInFull
	pollStepWaitAfterARejectionLoggedAsAWarning
	pollStepWaitForTheNext
)

type pollStep struct {
	kind             pollStepKind
	rejectionsInARow int
	delay            time.Duration
}

func nextPollAfter(end pollEnd, retriedAtOnce bool, rejectionsInARowBefore int, interval time.Duration, randomFraction float64) pollStep {
	switch {
	case end.kind == pollEndClosed:
		return pollStep{kind: pollStepStopClosed}
	case end.kind == pollEndURLUnusable:
		return pollStep{kind: pollStepStopURLUnusable}
	case end.kind == pollEndNetworkFailure && !retriedAtOnce:
		return pollStep{kind: pollStepRetryAtOnce, rejectionsInARow: rejectionsInARowBefore}
	case end.kind == pollEndNetworkFailure, end.kind == pollEndTimedOut, end.kind == pollEndErrorStatus, end.kind == pollEndUnparsable:
		return pollStepAfterAFailure(end, rejectionsInARowBefore, interval, randomFraction)
	default:
		return pollStep{kind: pollStepWaitForTheNext, delay: interval}
	}
}

func pollStepAfterAFailure(end pollEnd, rejectionsInARowBefore int, interval time.Duration, randomFraction float64) pollStep {
	retry := retryOfAFailedPoll(failedPoll{
		pollRejected:           end.kind == pollEndErrorStatus && IsRejectionStatus(end.status),
		rejectionsInARowBefore: rejectionsInARowBefore,
		randomFraction:         randomFraction,
		pollingInterval:        interval,
	})
	step := pollStep{rejectionsInARow: retry.rejectionsInARow, delay: retry.wait}
	switch retry.kind {
	case rejectionReportedInFull:
		step.kind = pollStepWaitAfterARejectionReportedInFull
	case rejectionLoggedAsAWarning:
		step.kind = pollStepWaitAfterARejectionLoggedAsAWarning
	case anotherFailure:
		step.kind = pollStepWaitAfterFailure
		if end.delayNamedByServerKnown {
			step.delay = max(retry.wait, end.delayNamedByServer)
		}
	}
	return step
}

type pollRequestBody struct {
	ServerSDKKey        string      `json:"serverSdkKey"`
	SessionID           string      `json:"sessionId"`
	MetaContext         MetaContext `json:"metaContext"`
	LastUpdateTimestamp string      `json:"lastUpdateTimestamp,omitempty"`
}

type pollPayloadTimestamp struct {
	Timestamp string `json:"timestamp"`
}

func (polling *Polling) pollOnce(ctx context.Context, lastUpdateTimestamp string) pollEnd {
	end := polling.pollOnceUnlessClosed(ctx, lastUpdateTimestamp)
	if ctx.Err() != nil {
		end.kind = pollEndClosed
	}
	return end
}

func (polling *Polling) pollOnceUnlessClosed(ctx context.Context, lastUpdateTimestamp string) pollEnd {
	if polling.endpointErr != nil {
		return pollEnd{kind: pollEndURLUnusable, err: polling.endpointErr}
	}

	requestCtx, endRequest := context.WithTimeout(ctx, polling.timing.requestTimeout)
	defer endRequest()

	response, err := polling.post(requestCtx, lastUpdateTimestamp)
	if err != nil {
		return pollEndAfterRequestError(requestCtx, err, lastUpdateTimestamp)
	}
	defer discardResponseBody(response)

	switch {
	case response.StatusCode == http.StatusNoContent:
		return pollEnd{kind: pollEndUnchanged, lastUpdateTimestamp: lastUpdateTimestamp}
	case response.StatusCode < 200 || response.StatusCode > 299:
		return polling.pollEndAfterAnErrorStatus(response, lastUpdateTimestamp)
	}

	body, err := readWholeBody(response.Body)
	if errors.Is(err, errResponseBodyTooLong) {
		return pollEnd{kind: pollEndUnparsable, err: err, lastUpdateTimestamp: lastUpdateTimestamp}
	}
	if err != nil {
		return pollEndAfterRequestError(requestCtx, err, lastUpdateTimestamp)
	}
	var payload pollPayloadTimestamp
	if err := json.Unmarshal(body, &payload); err != nil {
		return pollEnd{kind: pollEndUnparsable, err: fmt.Errorf("transport: the SDK server answered with a body that is not JSON: %w", err), lastUpdateTimestamp: lastUpdateTimestamp}
	}
	if payload.Timestamp != "" {
		lastUpdateTimestamp = payload.Timestamp
	}

	if ctx.Err() != nil {
		return pollEnd{kind: pollEndClosed}
	}
	polling.deliver(string(body))
	return pollEnd{kind: pollEndDelivered, lastUpdateTimestamp: lastUpdateTimestamp}
}

func (polling *Polling) post(ctx context.Context, lastUpdateTimestamp string) (*http.Response, error) {
	body := pollRequestBody{
		ServerSDKKey:        polling.options.SDKKey,
		SessionID:           polling.sessionID,
		MetaContext:         polling.options.MetaContext,
		LastUpdateTimestamp: lastUpdateTimestamp,
	}
	request, err := polling.options.jsonRequest(ctx, polling.endpoint, body)
	if err != nil {
		return nil, err
	}
	return polling.options.HTTPClient.Do(request)
}

func pollEndAfterRequestError(requestCtx context.Context, err error, lastUpdateTimestamp string) pollEnd {
	if errors.Is(requestCtx.Err(), context.DeadlineExceeded) {
		return pollEnd{kind: pollEndTimedOut, err: errPollTimedOut, lastUpdateTimestamp: lastUpdateTimestamp}
	}
	return pollEnd{kind: pollEndNetworkFailure, err: err, lastUpdateTimestamp: lastUpdateTimestamp}
}

func (polling *Polling) pollEndAfterAnErrorStatus(response *http.Response, lastUpdateTimestamp string) pollEnd {
	end := pollEnd{
		kind:                pollEndErrorStatus,
		status:              response.StatusCode,
		err:                 polling.options.redactedStatusError(response),
		lastUpdateTimestamp: lastUpdateTimestamp,
	}
	if response.StatusCode == http.StatusTooManyRequests {
		end.delayNamedByServer, end.delayNamedByServerKnown = retryAfterDelay(response.Header.Get("Retry-After"), time.Now())
	}
	return end
}

func readWholeBody(body io.Reader) ([]byte, error) {
	whole, err := io.ReadAll(io.LimitReader(body, maxResponseBodyBytes+1))
	if err != nil {
		return nil, err
	}
	if len(whole) > maxResponseBodyBytes {
		return nil, errResponseBodyTooLong
	}
	return whole, nil
}
