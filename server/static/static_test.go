package static

import (
	"testing"

	"github.com/stretchr/testify/assert"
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
