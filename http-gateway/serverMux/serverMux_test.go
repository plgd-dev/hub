package serverMux_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/plgd-dev/hub/v2/http-gateway/serverMux"
	"github.com/stretchr/testify/require"
)

func TestServeMuxKeepsRequestMethod(t *testing.T) {
	mux := serverMux.New()
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
		err := mux.HandlePath(method, "/api/v1/items", func(w http.ResponseWriter, _ *http.Request, _ map[string]string) {
			_, _ = w.Write([]byte(method))
		})
		require.NoError(t, err)
	}
	err := mux.HandlePath(http.MethodGet, "/api/v1/onlyget", func(w http.ResponseWriter, _ *http.Request, _ map[string]string) {
		_, _ = w.Write([]byte(http.MethodGet))
	})
	require.NoError(t, err)

	tests := []struct {
		name     string
		path     string
		override string
		wantCode int
		wantBody string
	}{
		{name: "post form", path: "/api/v1/items", wantCode: http.StatusOK, wantBody: http.MethodPost},
		{name: "post form with method override delete", path: "/api/v1/items", override: http.MethodDelete, wantCode: http.StatusOK, wantBody: http.MethodPost},
		{name: "post form with method override get", path: "/api/v1/items", override: http.MethodGet, wantCode: http.StatusOK, wantBody: http.MethodPost},
		{name: "post form to get handler", path: "/api/v1/onlyget"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, tt.path, strings.NewReader("a=b"))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			if tt.override != "" {
				req.Header.Set("X-HTTP-Method-Override", tt.override)
			}
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if tt.wantCode == 0 {
				// must not be dispatched to the GET handler
				require.NotEqual(t, http.StatusOK, rec.Code)
				require.NotEqual(t, http.MethodGet, rec.Body.String())
				return
			}
			require.Equal(t, tt.wantCode, rec.Code)
			require.Equal(t, tt.wantBody, rec.Body.String())
		})
	}
}
