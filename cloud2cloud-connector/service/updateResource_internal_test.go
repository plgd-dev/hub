package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/plgd-dev/hub/v2/resource-aggregate/commands"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace/noop"
)

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func TestUpdateDeviceResourceResponseBody(t *testing.T) {
	var size atomic.Int64
	size.Store(1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.CopyN(w, zeroReader{}, size.Load())
	}))
	defer srv.Close()
	linkedCloud := newTestLinkedCloud("cloud", "owner")
	linkedCloud.Endpoint.URL = srv.URL
	linkedAccount := newTestLinkedAccount("account", "user")

	_, content, status, err := updateDeviceResource(context.Background(), noop.NewTracerProvider(), "deviceID", "/light", "application/json", []byte("{}"), linkedAccount, linkedCloud)
	require.NoError(t, err)
	require.Equal(t, commands.Status_OK, status)
	require.Len(t, content, 1)

	// the update was applied by the linked cloud, only its response is too large
	size.Store(maxLinkedCloudResponseBodySize + 1)
	_, content, status, err = updateDeviceResource(context.Background(), noop.NewTracerProvider(), "deviceID", "/light", "application/json", []byte("{}"), linkedAccount, linkedCloud)
	require.ErrorContains(t, err, "exceeds the limit")
	require.Equal(t, commands.Status_OK, status)
	require.Empty(t, content)
}
