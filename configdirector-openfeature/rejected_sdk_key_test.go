package configdirectoropenfeature_test

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	configdirectoropenfeature "github.com/ConfigDirector/go-sdks/configdirector-openfeature"
	"github.com/open-feature/go-sdk/openfeature"
	"github.com/open-feature/go-sdk/openfeature/isolated"
	"github.com/stretchr/testify/require"
)

type pipeListener struct {
	connections chan net.Conn
	closed      chan struct{}
	closeOnce   sync.Once
}

func (listener *pipeListener) Accept() (net.Conn, error) {
	select {
	case connection := <-listener.connections:
		return connection, nil
	case <-listener.closed:
		return nil, net.ErrClosed
	}
}

func (listener *pipeListener) Close() error {
	listener.closeOnce.Do(func() { close(listener.closed) })
	return nil
}

func (*pipeListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 80}
}

func (listener *pipeListener) dial(ctx context.Context, _ string, _ string) (net.Conn, error) {
	clientEnd, serverEnd := net.Pipe()
	select {
	case listener.connections <- serverEnd:
		return clientEnd, nil
	case <-listener.closed:
		return nil, net.ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func startSDKServerInTheBubble(t *testing.T, payload string) *sdkServer {
	t.Helper()
	listener := &pipeListener{connections: make(chan net.Conn), closed: make(chan struct{})}
	server := serveSDKServer(payload, func(handler http.Handler) *httptest.Server {
		served := &httptest.Server{Listener: listener, Config: &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}}
		served.Start()
		return served
	})
	server.httpClient = &http.Client{Transport: &http.Transport{DialContext: listener.dial, DisableKeepAlives: true}}
	t.Cleanup(server.Close)
	return server
}

func TestAProviderWhoseSDKKeyIsRejectedAnnouncesReadinessOnceALaterPollIsAccepted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server := startSDKServerInTheBubble(t, configState)
		server.rejectTheNextPollWith(http.StatusUnauthorized)
		options := server.options()
		options.Connection.PollingInterval = time.Minute
		provider, err := configdirectoropenfeature.NewProvider(options)
		require.NoError(t, err)
		api := isolated.NewAPI()
		t.Cleanup(func() { require.NoError(t, api.Shutdown(context.Background())) })
		client := api.NewClient()
		readiness := make(chan openfeature.EventDetails, 4)
		recordReadiness := func(details openfeature.EventDetails) { readiness <- details }
		client.AddHandler(openfeature.ProviderReady, &recordReadiness)

		err = api.SetProviderAndWait(t.Context(), provider)

		var initializationError *openfeature.ProviderInitError
		require.ErrorAs(t, err, &initializationError)
		require.Equal(t, openfeature.ProviderNotReadyCode, initializationError.ErrorCode)
		require.Equal(t, openfeature.ErrorState, client.State())

		time.Sleep(time.Minute)
		synctest.Wait()

		require.Len(t, readiness, 1)
		require.Equal(t, openfeature.ReadyState, client.State())
		require.Equal(t, "hello", client.String(t.Context(), "greeting", "fallback", openfeature.EvaluationContext{}))
	})
}
