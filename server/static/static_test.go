package static

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/argoproj/argo-workflows/v4/ui"
)

func TestReplaceBaseHRef(t *testing.T) {
	testCases := []struct {
		name        string
		data        string
		expected    string
		replaceWith string
	}{
		{
			name: "non-root basepath",
			data: `<!doctype html>
<html lang="en">
  <head>
    <meta charset="UTF-8">
    <title>Argo</title>
    <base href="/">
    <meta name="viewport" content="width=device-width,initial-scale=1">
    <meta name="robots" content="noindex">
    <link rel="icon" type="image/png" href="assets/favicon/favicon-32x32.png" sizes="32x32">
    <link rel="icon" type="image/png" href="assets/favicon/favicon-16x16.png" sizes="16x16">
    <script defer="defer" src="main.js"></script>
  </head>
  <body>
    <div id="app"></div>
  </body>
</html>`,
			expected: `<!doctype html>
<html lang="en">
  <head>
    <meta charset="UTF-8">
    <title>Argo</title>
    <base href="/path1/path2/path3/">
    <meta name="viewport" content="width=device-width,initial-scale=1">
    <meta name="robots" content="noindex">
    <link rel="icon" type="image/png" href="assets/favicon/favicon-32x32.png" sizes="32x32">
    <link rel="icon" type="image/png" href="assets/favicon/favicon-16x16.png" sizes="16x16">
    <script defer="defer" src="main.js"></script>
  </head>
  <body>
    <div id="app"></div>
  </body>
</html>`,
			replaceWith: `<base href="/path1/path2/path3/">`,
		},
		{
			name: "root basepath",
			data: `<!doctype html>
<html lang="en">
  <head>
    <meta charset="UTF-8">
    <title>Argo</title>
    <base href="/any/path/test/">
    <meta name="viewport" content="width=device-width,initial-scale=1">
    <meta name="robots" content="noindex">
    <link rel="icon" type="image/png" href="assets/favicon/favicon-32x32.png" sizes="32x32">
    <link rel="icon" type="image/png" href="assets/favicon/favicon-16x16.png" sizes="16x16">
    <script defer="defer" src="main.js"></script>
  </head>
  <body>
    <div id="app"></div>
  </body>
</html>`,
			expected: `<!doctype html>
<html lang="en">
  <head>
    <meta charset="UTF-8">
    <title>Argo</title>
    <base href="/">
    <meta name="viewport" content="width=device-width,initial-scale=1">
    <meta name="robots" content="noindex">
    <link rel="icon" type="image/png" href="assets/favicon/favicon-32x32.png" sizes="32x32">
    <link rel="icon" type="image/png" href="assets/favicon/favicon-16x16.png" sizes="16x16">
    <script defer="defer" src="main.js"></script>
  </head>
  <body>
    <div id="app"></div>
  </body>
</html>`,
			replaceWith: `<base href="/">`,
		},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			result := replaceBaseHRef(testCase.data, testCase.replaceWith)
			assert.Equal(t, testCase.expected, result)
		})
	}
}

func TestReplaceBaseHRefMinified(t *testing.T) {
	// html-webpack-plugin's minified output: one line, and the tag may carry a
	// self-closing slash. Only the base tag may change.
	for _, tag := range []string{`<base href="/">`, `<base href="/"/>`, `<base href="/" />`} {
		data := `<head><meta charset="UTF-8"/>` + tag + `<link rel="preload" href="assets/fonts/Heebo-Regular.woff2" as="font" crossorigin/><script src="assets/js/theme-boot.js"></script></head>`
		expected := `<head><meta charset="UTF-8"/><base href="/argo/"><link rel="preload" href="assets/fonts/Heebo-Regular.woff2" as="font" crossorigin/><script src="assets/js/theme-boot.js"></script></head>`
		assert.Equal(t, expected, replaceBaseHRef(data, `<base href="/argo/">`), tag)
	}
}

func TestContentSecurityPolicy(t *testing.T) {
	policy := contentSecurityPolicy("DENY")
	assert.Contains(t, policy, "script-src 'self';")
	assert.NotContains(t, policy, "script-src 'self' 'unsafe-inline'")
	assert.Contains(t, policy, "object-src 'none'")
	assert.Contains(t, policy, "base-uri 'self'")
	assert.Contains(t, policy, "frame-ancestors 'none'")

	assert.Contains(t, contentSecurityPolicy("SAMEORIGIN"), "frame-ancestors 'self'")
	// No X-Frame-Options (embedding allowed) means no frame-ancestors either.
	assert.NotContains(t, contentSecurityPolicy(""), "frame-ancestors")
}

func TestFilesServerCachingAndCompression(t *testing.T) {
	srv := NewFilesServer("/", false, "SAMEORIGIN", "", ui.Embedded)

	// Index HTML: no-cache + ETag + gzip negotiation + 304 support
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	srv.ServerFiles(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "no-cache", rec.Header().Get("Cache-Control"))
	assert.NotEmpty(t, rec.Header().Get("ETag"))
	assert.Contains(t, rec.Header().Get("Vary"), "Accept-Encoding")

	// Conditional 304 on matching ETag
	req304 := httptest.NewRequest(http.MethodGet, "/", nil)
	req304.Header.Set("If-None-Match", rec.Header().Get("ETag"))
	rec304 := httptest.NewRecorder()
	srv.ServerFiles(rec304, req304)
	assert.Equal(t, http.StatusNotModified, rec304.Code)

	// Helper classification for hashed assets and fonts
	assert.True(t, isImmutableAsset("/main.3a43dac168d042313624.js"))
	assert.True(t, isImmutableAsset("/assets/fonts/fa-solid-900.woff2"))
	assert.False(t, isImmutableAsset("/index.html"))
	assert.False(t, isImmutableAsset("/assets/js/theme-boot.js"))
}
