package static

import (
	"bytes"
	"embed"
	"fmt"
	"io/fs"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/argoproj/argo-workflows/v4"
	"github.com/argoproj/argo-workflows/v4/ui"
)

type FilesServer struct {
	baseHRef        string
	hsts            bool
	xframeOpts      string
	corsAllowOrigin string
	staticAssets    embed.FS
}

// Matches the one `<base href="...">` tag, with or without a self-closing
// slash. `[^"]*` keeps the match inside the attribute: a lazy `.*?` needs a
// literal `">` and, on a `<base href="/"/>` tag, ran on to the next one in the
// document.
var baseHRefRegex = regexp.MustCompile(`<base href="[^"]*"\s*/?>`)

func NewFilesServer(baseHRef string, hsts bool, xframeOpts string, corsAllowOrigin string, staticAssets embed.FS) *FilesServer {
	return &FilesServer{baseHRef, hsts, xframeOpts, corsAllowOrigin, staticAssets}
}

func (s *FilesServer) ServerFiles(w http.ResponseWriter, r *http.Request) {
	if s.xframeOpts != "" {
		w.Header().Set("X-Frame-Options", s.xframeOpts)
	}

	if s.corsAllowOrigin != "" {
		w.Header().Set("Access-Control-Allow-Origin", s.corsAllowOrigin)
		if r.Method == http.MethodOptions { // Set CORS headers for preflight request
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			w.Header().Set("Access-Control-Allow-Methods", "POST, GET, OPTIONS, PUT, DELETE")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}

	w.Header().Set("Content-Security-Policy", contentSecurityPolicy(s.xframeOpts))
	if s.hsts {
		w.Header().Set("Strict-Transport-Security", "max-age=31536000")
	}

	if r.URL.Path == "/" || !s.uiAssetExists(r.URL.Path) {
		data, err := s.getIndexData()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}

		modTime, err := time.Parse(argo.GetVersion().BuildDate, time.RFC3339)
		if err != nil {
			modTime = time.Now()
		}
		http.ServeContent(w, r, "index.html", modTime, bytes.NewReader(data))
	} else {
		staticFS, _ := fs.Sub(s.staticAssets, ui.EMBED_PATH)
		http.FileServer(http.FS(staticFS)).ServeHTTP(w, r)
	}
}

func (s *FilesServer) getIndexData() ([]byte, error) {
	data, err := s.staticAssets.ReadFile(ui.EMBED_PATH + "/index.html")
	if err != nil {
		return data, err
	}
	if s.baseHRef != "/" && s.baseHRef != "" {
		data = []byte(replaceBaseHRef(string(data), fmt.Sprintf(`<base href="/%s/">`, strings.Trim(s.baseHRef, "/"))))
	}

	return data, nil
}

func (s *FilesServer) uiAssetExists(filename string) bool {
	f, err := s.staticAssets.Open(ui.EMBED_PATH + filename)
	if err != nil {
		return false
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil {
		return false
	}
	return !stat.IsDir()
}

// contentSecurityPolicy is the policy for the UI and its assets.
//
//   - script-src has no 'unsafe-inline': the UI ships no inline scripts (the
//     pre-paint theme script is assets/js/theme-boot.js).
//   - style-src keeps 'unsafe-inline': Monaco, Chart.js and the tooltip library
//     inject <style> elements at runtime. The app's own CSS is extracted files.
//   - img-src allows `data:` for the Monaco editor's inline squiggle images.
//   - frame-ancestors mirrors --x-frame-options, so deployments that allow
//     embedding (for example the workflow widgets) keep working.
func contentSecurityPolicy(xframeOpts string) string {
	directives := []string{
		"default-src 'self'",
		"script-src 'self'",
		"style-src 'self' 'unsafe-inline'",
		"img-src 'self' data:",
		"object-src 'none'",
		"base-uri 'self'",
		"form-action 'self'",
	}
	switch strings.ToUpper(strings.TrimSpace(xframeOpts)) {
	case "DENY":
		directives = append(directives, "frame-ancestors 'none'")
	case "SAMEORIGIN":
		directives = append(directives, "frame-ancestors 'self'")
	}
	return strings.Join(directives, "; ")
}

func replaceBaseHRef(data string, replaceWith string) string {
	return baseHRefRegex.ReplaceAllString(data, replaceWith)
}
