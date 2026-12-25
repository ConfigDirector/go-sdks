package configdirectoropenfeature

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/ConfigDirector/go-sdks/configdirector"
	"github.com/ConfigDirector/go-sdks/configdirector/wrapper"
	"github.com/open-feature/go-sdk/openfeature"
)

const (
	providerName             = "configdirector"
	loggerComponentAttribute = "configdirector-openfeature"
	noConfigStateInTime      = "No config arrived from ConfigDirector within the connection timeout. Flags resolve to their in-code default values until config arrives."

	timeAllowedForOpenFeatureToRecordTheFailure = time.Second
)

// Provider is an OpenFeature provider backed by the ConfigDirector Go server SDK.
//
// Create one with NewProvider and register it with OpenFeature; read values through an
// OpenFeature client. The provider owns a ConfigDirector client: it connects as soon as it is
// created, waits for the first config state when OpenFeature initializes it, and closes the
// client when OpenFeature shuts it down. Targeting rules are evaluated locally, so an evaluation
// makes no network calls.
//
// The OpenFeature evaluation context maps onto the ConfigDirector UserContext: the targeting
// key, or failing that an "id" attribute, becomes ID; a "kind" attribute becomes Kind, the
// context kind, with user when it is left out; a "name" attribute becomes Name; a "traits"
// attribute holding a map[string]any becomes Traits; and a boolean "anonymous" attribute becomes
// Anonymous. A "kind" inside "traits" is an ordinary trait. An evaluation whose context has an
// invalid kind still resolves successfully, to the value for no context, and the SDK logs the
// error. A context with neither a targeting key nor an "id" attribute skips percentage rollouts: it
// resolves to the default targeting rule value with the reason DEFAULT. A context that does not meet
// a config's prerequisites resolves to the config's not-met value, also with the reason DEFAULT.
//
// A resolved value's variant is the name of the variation that was served, or the value's id for a
// config without variations or an unnamed variation.
//
// If the first config state does not arrive within the connection timeout, or ConfigDirector
// rejects the SDK key, initialization fails with a *openfeature.ProviderInitError whose ErrorCode
// is openfeature.ProviderNotReadyCode: openfeature.SetProviderAndWait returns an error wrapping
// it, OpenFeature reports ErrorState, and evaluations return their in-code default value with the
// error code PROVIDER_NOT_READY. Either way the provider keeps connecting, after a rejection on the
// rejection schedule of 1, 2, 4, 8, 16 and 32 minutes, then every 60 minutes, and emits
// PROVIDER_READY once config state arrives, and OpenFeature reports ReadyState from then on. To
// start without waiting for ConfigDirector, register the provider with openfeature.SetProvider
// instead, or handle the error.
// The provider emits PROVIDER_CONFIGURATION_CHANGED whenever config state is updated, naming the
// flags the update carried and the flags that depend on them, followed by the flags that were
// removed.
//
// A client's Track reports to ConfigDirector that something happened, such as a completed checkout;
// see Provider.Track.
type Provider struct {
	client  *configdirector.Client
	logger  *slog.Logger
	events  chan openfeature.Event
	closing chan struct{}

	mutex              sync.Mutex
	startup            startup
	configStateArrived bool
	closeOnce          sync.Once
}

var (
	_ openfeature.FeatureProvider = (*Provider)(nil)
	_ openfeature.StateHandler    = (*Provider)(nil)
	_ openfeature.EventHandler    = (*Provider)(nil)
	_ openfeature.Tracker         = (*Provider)(nil)
)

// NewProvider creates a provider whose ConfigDirector client is built from options, exactly as
// configdirector.NewClient builds one, and starts connecting at once. The client reports this
// provider's name and Version to ConfigDirector. Handlers in options.Hooks run after the
// provider's own. It returns the error configdirector.NewClient returns for invalid options. In
// configdirector.ConnectionModeOffline the provider needs no SDK key, serves the values in options
// without connecting, and is ready as soon as OpenFeature initializes it.
//
// Register the provider with OpenFeature right after creating it: a config state update that
// arrives before OpenFeature reads the provider's events waits for it, and so does the client.
func NewProvider(options configdirector.Options) (*Provider, error) {
	return newProvider(func(providerHooks configdirector.Hooks) (*configdirector.Client, error) {
		options.Hooks = hooksInOrder(providerHooks, options.Hooks)
		return wrapper.NewClient(wrapper.OpenFeatureProvider, Version, options)
	}, loggerFrom(options.Logger))
}

func newProvider(open func(hooks configdirector.Hooks) (*configdirector.Client, error), logger *slog.Logger) (*Provider, error) {
	provider := &Provider{
		logger:  logger,
		events:  make(chan openfeature.Event, 1),
		closing: make(chan struct{}),
	}
	client, err := open(configdirector.Hooks{
		OnReady:          provider.recordTheFirstConfigState,
		OnConfigsUpdated: provider.announceChangedFlags,
	})
	if err != nil {
		return nil, err
	}
	provider.client = client
	return provider, nil
}

func loggerFrom(configured *slog.Logger) *slog.Logger {
	if configured == nil {
		configured = slog.Default()
	}
	return configured.With(slog.String("component", loggerComponentAttribute))
}

func hooksInOrder(first configdirector.Hooks, then configdirector.Hooks) configdirector.Hooks {
	hooks := then
	hooks.OnReady = readyHandlersInOrder(first.OnReady, then.OnReady)
	hooks.OnConfigsUpdated = updateHandlersInOrder(first.OnConfigsUpdated, then.OnConfigsUpdated)
	return hooks
}

func readyHandlersInOrder(first func(), then func()) func() {
	if then == nil {
		return first
	}
	return func() {
		first()
		then()
	}
}

func updateHandlersInOrder(first func(configdirector.ConfigsUpdated), then func(configdirector.ConfigsUpdated)) func(configdirector.ConfigsUpdated) {
	if then == nil {
		return first
	}
	return func(update configdirector.ConfigsUpdated) {
		first(update)
		then(update)
	}
}

// Metadata names the provider to OpenFeature.
func (*Provider) Metadata() openfeature.Metadata {
	return openfeature.Metadata{Name: providerName}
}

// Hooks returns no hooks: the provider adds none to an evaluation.
func (*Provider) Hooks() []openfeature.Hook {
	return nil
}

// Init waits for the first config state for the client's connection timeout. It returns nil once
// config state arrived, a *openfeature.ProviderInitError whose ErrorCode is
// openfeature.ProviderNotReadyCode when the timeout elapsed first, as it does when ConfigDirector
// rejects the SDK key, and configdirector.ErrClientClosed when the provider was shut down first.
// OpenFeature calls it when the provider is registered.
func (provider *Provider) Init(_ openfeature.EvaluationContext) error {
	err := provider.client.WaitForReady(context.Background())

	switch initializationOutcomeFor(err) {
	case initializationFailsOnAClosedClient:
		return err
	case initializationFailsWithoutConfigState:
		provider.scheduleTheReadinessCheck()
		return &openfeature.ProviderInitError{ErrorCode: openfeature.ProviderNotReadyCode, Message: noConfigStateInTime}
	case initializationSucceeds:
		provider.mutex.Lock()
		provider.startup = startupReady
		provider.mutex.Unlock()
	}
	return nil
}

type initializationOutcome int

const (
	initializationSucceeds initializationOutcome = iota
	initializationFailsWithoutConfigState
	initializationFailsOnAClosedClient
)

func initializationOutcomeFor(waitError error) initializationOutcome {
	switch {
	case waitError == nil:
		return initializationSucceeds
	case errors.Is(waitError, configdirector.ErrClientClosed):
		return initializationFailsOnAClosedClient
	default:
		return initializationFailsWithoutConfigState
	}
}

type startup int

const (
	startupInitializing startup = iota
	startupAwaitingTheRecordedFailure
	startupAwaitingConfigState
	startupReady
)

func (provider *Provider) scheduleTheReadinessCheck() {
	provider.mutex.Lock()
	provider.startup = startupAwaitingTheRecordedFailure
	provider.mutex.Unlock()
	go provider.announceReadinessOnceTheFailureIsRecorded()
}

func (provider *Provider) announceReadinessOnceTheFailureIsRecorded() {
	select {
	case <-time.After(timeAllowedForOpenFeatureToRecordTheFailure):
	case <-provider.closing:
		return
	}

	provider.mutex.Lock()
	provider.startup = startupAwaitingConfigState
	provider.mutex.Unlock()
	provider.announceReadiness()
}

// Shutdown closes the ConfigDirector client, which sends the telemetry collected since the last
// report. OpenFeature calls it when the provider is replaced or OpenFeature shuts down. Calling
// it more than once is harmless.
func (provider *Provider) Shutdown() {
	provider.closeOnce.Do(func() {
		close(provider.closing)
		if err := provider.client.Close(); err != nil {
			provider.logger.Warn("The ConfigDirector client did not close cleanly", slog.Any("cause", err))
		}
	})
}

// EventChannel delivers the provider's events to OpenFeature: PROVIDER_CONFIGURATION_CHANGED on
// every config state update and PROVIDER_READY when config state arrives after initialization
// failed without it. The channel holds one event; a further event waits until OpenFeature reads
// it.
func (provider *Provider) EventChannel() <-chan openfeature.Event {
	return provider.events
}

func (provider *Provider) announceChangedFlags(update configdirector.ConfigsUpdated) {
	provider.deliverToOpenFeature(openfeature.Event{
		ProviderName:         providerName,
		EventType:            openfeature.ProviderConfigChange,
		ProviderEventDetails: openfeature.ProviderEventDetails{FlagChanges: slices.Concat(update.Keys, update.RemovedKeys)},
	})
}

type readinessAnnouncer int

const (
	initializationAnnouncesReadiness readinessAnnouncer = iota
	readinessCheckAnnouncesReadiness
	firstConfigStateAnnouncesReadiness
	providerAnnouncesReadiness
	readinessWasAnnounced
)

func readinessAnnouncerFor(phase startup, configStateArrived bool) readinessAnnouncer {
	switch phase {
	case startupInitializing:
		return initializationAnnouncesReadiness
	case startupAwaitingTheRecordedFailure:
		return readinessCheckAnnouncesReadiness
	case startupAwaitingConfigState:
		if configStateArrived {
			return providerAnnouncesReadiness
		}
		return firstConfigStateAnnouncesReadiness
	case startupReady:
		return readinessWasAnnounced
	}
	panic(fmt.Sprintf("configdirector-openfeature: the startup phase %d has no readiness announcer", phase))
}

func (provider *Provider) recordTheFirstConfigState() {
	provider.mutex.Lock()
	provider.configStateArrived = true
	provider.mutex.Unlock()
	provider.announceReadiness()
}

func (provider *Provider) announceReadiness() {
	provider.mutex.Lock()
	switch readinessAnnouncerFor(provider.startup, provider.configStateArrived) {
	case initializationAnnouncesReadiness, readinessCheckAnnouncesReadiness, firstConfigStateAnnouncesReadiness, readinessWasAnnounced:
		provider.mutex.Unlock()
	case providerAnnouncesReadiness:
		provider.startup = startupReady
		provider.mutex.Unlock()
		provider.deliverToOpenFeature(openfeature.Event{
			ProviderName:         providerName,
			EventType:            openfeature.ProviderReady,
			ProviderEventDetails: openfeature.ProviderEventDetails{Message: "The first config state arrived"},
		})
	}
}

func (provider *Provider) deliverToOpenFeature(event openfeature.Event) {
	select {
	case provider.events <- event:
	case <-provider.closing:
	}
}

// BooleanEvaluation evaluates flag as a boolean.
func (provider *Provider) BooleanEvaluation(_ context.Context, flag string, defaultValue bool, flattenedContext openfeature.FlattenedContext) openfeature.BoolResolutionDetail {
	return resolutionOf(flag, defaultValue, flattenedContext, provider.client.BoolValueDetails)
}

// StringEvaluation evaluates flag as text.
func (provider *Provider) StringEvaluation(_ context.Context, flag string, defaultValue string, flattenedContext openfeature.FlattenedContext) openfeature.StringResolutionDetail {
	return resolutionOf(flag, defaultValue, flattenedContext, provider.client.StringValueDetails)
}

// FloatEvaluation evaluates flag as a number.
func (provider *Provider) FloatEvaluation(_ context.Context, flag string, defaultValue float64, flattenedContext openfeature.FlattenedContext) openfeature.FloatResolutionDetail {
	return resolutionOf(flag, defaultValue, flattenedContext, provider.client.FloatValueDetails)
}

// IntEvaluation evaluates flag as a whole number.
func (provider *Provider) IntEvaluation(_ context.Context, flag string, defaultValue int64, flattenedContext openfeature.FlattenedContext) openfeature.IntResolutionDetail {
	return resolutionOf(flag, defaultValue, flattenedContext, provider.client.IntValueDetails)
}

// ObjectEvaluation evaluates flag as a JSON document, decoded as encoding/json decodes into an
// any: an object becomes a map[string]any, an array a []any, a number a float64. When
// defaultValue is a map or a struct, only a JSON object is served, and when it is a slice or an
// array, only a JSON array; any other document resolves to defaultValue with TYPE_MISMATCH. It
// returns defaultValue as given when the flag falls back.
func (provider *Provider) ObjectEvaluation(_ context.Context, flag string, defaultValue any, flattenedContext openfeature.FlattenedContext) openfeature.InterfaceResolutionDetail {
	return documentResolutionOf(flag, defaultValue, flattenedContext, provider.client.JSONValueDetails)
}

// Track reports to ConfigDirector that something happened, such as a completed checkout, so it can
// be counted. OpenFeature calls it from a client's Track, with the evaluation contexts already
// merged. The event is sent with the next telemetry batch, and Track returns nothing, never panics,
// and does nothing in configdirector.ConnectionModeOffline or after Shutdown.
//
// The details' value is sent as the event's value, and their attributes as the event's details.
// OpenFeature Go has no way to say an event has no value, and attributes can only be added to details
// that have one, as in openfeature.NewTrackingEventDetails(0).Add("plan", "pro"), so a value of 0 is
// sent as no value. The evaluation context maps onto the context the event happened for as it does on
// an evaluation.
//
// An event counts for an experiment only when its evaluation context has the targeting key, or the
// "id" attribute, the experiment's flag was evaluated with. Without one, the event is still reported.
// The identifier of a context marked anonymous is not sent, and when a context's kind is invalid the
// SDK logs the error and sends the event without a context.
//
// A telemetry batch holds at most 1,000 tracked events, and events beyond that are not reported. An
// event whose name does not have 1 to 150 characters is not reported. Attributes with more than 20
// keys, larger than 1 KB as JSON, or holding a value encoding/json cannot write, and a value that is
// not a finite number, are left out and the event is still reported. Each of these logs one warning
// per telemetry batch.
func (provider *Provider) Track(_ context.Context, trackingEventName string, evaluationContext openfeature.EvaluationContext, details openfeature.TrackingEventDetails) {
	provider.client.Track(trackingEventName, userContextFrom(flattenedContextOf(evaluationContext)), trackOptionsFrom(details))
}

func trackOptionsFrom(details openfeature.TrackingEventDetails) configdirector.TrackOptions {
	var options configdirector.TrackOptions
	if value := details.Value(); value != 0 {
		options.Value = value
	}
	if attributes := details.Attributes(); len(attributes) > 0 {
		options.Details = attributes
	}
	return options
}

func documentResolutionOf(flag string, defaultValue any, flattenedContext openfeature.FlattenedContext, read func(key string, target any, userContext configdirector.UserContext) (configdirector.EvaluationDetails, error)) openfeature.InterfaceResolutionDetail {
	value := defaultValue
	details, err := read(flag, &value, userContextFrom(flattenedContext))
	if err != nil {
		return openfeature.InterfaceResolutionDetail{
			Value:                    defaultValue,
			ProviderResolutionDetail: resolutionErrorDetail(openfeature.NewGeneralResolutionError(err.Error())),
		}
	}
	if requiredShape, missing := missingShape(value, defaultValue); !details.UsedDefault && missing {
		return openfeature.InterfaceResolutionDetail{Value: defaultValue, ProviderResolutionDetail: typeMismatchDetail(flag, requiredShape)}
	}
	return openfeature.InterfaceResolutionDetail{Value: value, ProviderResolutionDetail: resolutionDetailFor(flag, details)}
}

func missingShape(document any, defaultValue any) (requiredShape string, missing bool) {
	switch reflect.ValueOf(defaultValue).Kind() {
	case reflect.Map, reflect.Struct:
		_, isObject := document.(map[string]any)
		return "a JSON object", !isObject
	case reflect.Slice, reflect.Array:
		_, isArray := document.([]any)
		return "a JSON array", !isArray
	default:
		return "", false
	}
}

func resolutionOf[T any](flag string, defaultValue T, flattenedContext openfeature.FlattenedContext, read func(key string, defaultValue T, userContext configdirector.UserContext) (T, configdirector.EvaluationDetails)) openfeature.GenericResolutionDetail[T] {
	value, details := read(flag, defaultValue, userContextFrom(flattenedContext))
	return openfeature.GenericResolutionDetail[T]{Value: value, ProviderResolutionDetail: resolutionDetailFor(flag, details)}
}
