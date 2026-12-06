package apiserver

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/argoproj/argo-workflows/v4/util/logging"
)

func TestMultiValueHeader(t *testing.T) {
	for _, tt := range []struct {
		name    string
		headers []string
		values  []string
		want    string
	}{
		{name: "single value", headers: []string{"X-Forwarded-For"}, values: []string{"192.0.2.1"}, want: ""},
		{name: "absent", headers: []string{"X-Forwarded-For"}, want: ""},
		{name: "repeated header line", headers: []string{"X-Forwarded-For"}, values: []string{"192.0.2.1", "192.0.2.2"}, want: "X-Forwarded-For"},
		{name: "comma-joined values", headers: []string{"X-Forwarded-For"}, values: []string{"192.0.2.1, 192.0.2.2"}, want: "X-Forwarded-For"},
		{name: "first offending header wins", headers: []string{"X-Real-IP", "X-Forwarded-For"}, values: []string{"203.0.113.5, 203.0.113.6"}, want: "X-Forwarded-For"},
		{name: "header name case is irrelevant", headers: []string{"x-forwarded-for"}, values: []string{"192.0.2.1", "192.0.2.2"}, want: "x-forwarded-for"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/info", nil)
			for _, v := range tt.values {
				r.Header.Add("X-Forwarded-For", v)
			}
			assert.Equal(t, tt.want, multiValueHeader(r, tt.headers))
		})
	}
}

func TestMultiValueHeaderWarningLogsOnce(t *testing.T) {
	var out bytes.Buffer
	var mu sync.Mutex
	called := 0
	handler := newMultiValueHeaderWarning([]string{"X-Forwarded-For"}, logging.NewSlogLoggerCustom(logging.Warn, logging.Text, &out))(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			called++
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		}),
	)
	serve := func(values ...string) {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/info", nil)
		for _, v := range values {
			r.Header.Add("X-Forwarded-For", v)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		require.Equal(t, http.StatusNoContent, w.Code)
	}

	serve("192.0.2.1")
	assert.Empty(t, out.String(), "a single value is the expected shape and raises no warning")

	serve("192.0.2.1", "192.0.2.2")
	serve("192.0.2.1, 192.0.2.2")
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { serve("192.0.2.1", "192.0.2.2") })
	}
	wg.Wait()

	assert.Equal(t, 1, strings.Count(out.String(), "rate-limit key header"), "the warning is logged once, however many requests carry several values")
	assert.Contains(t, out.String(), "header=X-Forwarded-For")
	assert.Equal(t, 11, called, "every request still reaches the handler")
}
