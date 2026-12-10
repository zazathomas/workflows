package apiserver

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAPIGzipMiddleware(t *testing.T) {
	payload := strings.Repeat(`{"name":"workflow","phase":"Succeeded"},`, 64)
	handler := apiGzipMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/v1/workflow-events/") || r.URL.Path == "/api/v1/extensions/runner-fleet/logs" {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: hello\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(payload))
	}))

	t.Run("compresses JSON API responses", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/workflows/default", nil)
		req.Header.Set("Accept-Encoding", "gzip, deflate, br")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)
		assert.Equal(t, "gzip", rec.Header().Get("Content-Encoding"))
		assert.Contains(t, rec.Header().Get("Vary"), "Accept-Encoding")
		assert.Less(t, rec.Body.Len(), len(payload)/4, "JSON payload should compress substantially")

		gr, err := gzip.NewReader(rec.Body)
		require.NoError(t, err)
		defer func() { _ = gr.Close() }()
		raw, err := io.ReadAll(gr)
		require.NoError(t, err)
		assert.Equal(t, payload, string(raw))
	})

	t.Run("skips SSE and log streams", func(t *testing.T) {
		for _, path := range []string{"/api/v1/workflow-events/default", "/api/v1/extensions/runner-fleet/logs", "/assets/main.js"} {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header.Set("Accept-Encoding", "gzip")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			require.Equal(t, http.StatusOK, rec.Code, path)
			assert.Empty(t, rec.Header().Get("Content-Encoding"), path)
		}
	})
}
