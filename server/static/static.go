package static

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"regexp"
	"strings"
	"sync"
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
	staticFS        fs.FS
	fileServer      http.Handler

	indexOnce  sync.Once
	indexData  []byte
	indexGzip  []byte
	indexETag  string
	indexErr   error
	modTime    time.Time
	buildETag  string
	gzipCache  sync.Map // cleanPath -> []byte
}

// Matches the one `<base href="...">` tag, with or without a self-closing
// slash. `[^"]*` keeps the match inside the attribute: a lazy `.*?` needs a
// literal `">` and, on a `<base href="/"/>` tag, ran on to the next one in the
// document.
var baseHRefRegex = regexp.MustCompile(`<base href="[^"]*"\s*/?>`)

// Matches webpack content-hashed assets (e.g. main.a1b2c3d4e5f6.js, route-workflows.0123456789ab.css).
var contentHashAssetRegex = regexp.MustCompile(`\.[0-9a-f]{8,}\.(js|css)$`)

func NewFilesServer(baseHRef string, hsts bool, xframeOpts string, corsAllowOrigin string, staticAssets embed.FS) *FilesServer {
	staticFS, _ := fs.Sub(staticAssets, ui.EMBED_PATH)
	ver := argo.GetVersion()
	modTime, err := time.Parse(ver.BuildDate, time.RFC3339)
	if err != nil {
		modTime = time.Now().UTC().Truncate(time.Second)
	}
	sum := sha256.Sum256([]byte(ver.Version + "|" + ver.GitCommit + "|" + ver.BuildDate))
	return &FilesServer{
		baseHRef:        baseHRef,
		hsts:            hsts,
		xframeOpts:      xframeOpts,
		corsAllowOrigin: corsAllowOrigin,
		staticAssets:    staticAssets,
		staticFS:        staticFS,
		fileServer:      http.FileServer(http.FS(staticFS)),
		modTime:         modTime,
		buildETag:       hex.EncodeToString(sum[:8]),
	}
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

	cleanPath := path.Clean("/" + r.URL.Path)
	if cleanPath == "/" || strings.HasSuffix(cleanPath, ".br") || strings.HasSuffix(cleanPath, ".gz") || !s.uiAssetExists(cleanPath) {
		s.serveIndex(w, r)
		return
	}

	s.serveAsset(w, r, cleanPath)
}

func (s *FilesServer) loadIndex() {
	s.indexOnce.Do(func() {
		data, err := s.getIndexData()
		if err != nil {
			s.indexErr = err
			return
		}
		s.indexData = data
		sum := sha256.Sum256(data)
		s.indexETag = `"` + hex.EncodeToString(sum[:12]) + `"`
		if gz, err := gzipBytes(data); err == nil && len(gz) < len(data) {
			s.indexGzip = gz
		}
	})
}

func (s *FilesServer) serveIndex(w http.ResponseWriter, r *http.Request) {
	s.loadIndex()
	if s.indexErr != nil {
		http.Error(w, s.indexErr.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Vary", "Accept-Encoding")
	w.Header().Set("ETag", s.indexETag)
	if matchesETag(r.Header.Get("If-None-Match"), s.indexETag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if len(s.indexGzip) > 0 && acceptsEncoding(r.Header.Get("Accept-Encoding"), "gzip") {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Content-Length", fmt.Sprint(len(s.indexGzip)))
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(s.indexGzip)
		}
		return
	}
	http.ServeContent(w, r, "index.html", s.modTime, bytes.NewReader(s.indexData))
}

func (s *FilesServer) serveAsset(w http.ResponseWriter, r *http.Request, cleanPath string) {
	if isImmutableAsset(cleanPath) {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "public, max-age=300")
	}
	pathHash := sha256.Sum256([]byte(cleanPath))
	etag := fmt.Sprintf(`"%s-%x"`, s.buildETag, pathHash[:6])
	w.Header().Set("ETag", etag)
	w.Header().Set("Vary", "Accept-Encoding")
	if matchesETag(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	ae := r.Header.Get("Accept-Encoding")
	if acceptsEncoding(ae, "br") && s.uiAssetExists(cleanPath+".br") {
		if raw, err := s.staticAssets.ReadFile(ui.EMBED_PATH + cleanPath + ".br"); err == nil {
			s.writeEncodedAsset(w, r, cleanPath, "br", raw)
			return
		}
	}
	if acceptsEncoding(ae, "gzip") {
		if s.uiAssetExists(cleanPath + ".gz") {
			if raw, err := s.staticAssets.ReadFile(ui.EMBED_PATH + cleanPath + ".gz"); err == nil {
				s.writeEncodedAsset(w, r, cleanPath, "gzip", raw)
				return
			}
		}
		if isCompressibleAsset(cleanPath) {
			if gz := s.cachedGzip(cleanPath); len(gz) > 0 {
				s.writeEncodedAsset(w, r, cleanPath, "gzip", gz)
				return
			}
		}
	}

	s.fileServer.ServeHTTP(w, r)
}

func (s *FilesServer) writeEncodedAsset(w http.ResponseWriter, r *http.Request, cleanPath, encoding string, raw []byte) {
	if ct := mime.TypeByExtension(path.Ext(cleanPath)); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.Header().Set("Content-Encoding", encoding)
	w.Header().Set("Content-Length", fmt.Sprint(len(raw)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(raw)
	}
}

func (s *FilesServer) cachedGzip(cleanPath string) []byte {
	if v, ok := s.gzipCache.Load(cleanPath); ok {
		return v.([]byte)
	}
	raw, err := s.staticAssets.ReadFile(ui.EMBED_PATH + cleanPath)
	if err != nil || len(raw) < 1024 {
		s.gzipCache.Store(cleanPath, []byte(nil))
		return nil
	}
	gz, err := gzipBytes(raw)
	if err != nil || len(gz) >= len(raw) {
		s.gzipCache.Store(cleanPath, []byte(nil))
		return nil
	}
	s.gzipCache.Store(cleanPath, gz)
	return gz
}

func gzipBytes(raw []byte) ([]byte, error) {
	var buf bytes.Buffer
	gw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	if _, err = gw.Write(raw); err != nil {
		_ = gw.Close()
		return nil, err
	}
	if err = gw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func isImmutableAsset(cleanPath string) bool {
	return contentHashAssetRegex.MatchString(cleanPath) || strings.HasPrefix(cleanPath, "/assets/fonts/")
}

func isCompressibleAsset(cleanPath string) bool {
	switch path.Ext(cleanPath) {
	case ".js", ".css", ".json", ".svg", ".html", ".txt":
		return true
	}
	return false
}

func acceptsEncoding(header, encoding string) bool {
	for _, part := range strings.Split(header, ",") {
		name, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		if strings.EqualFold(strings.TrimSpace(name), encoding) {
			if strings.Contains(params, "q=0") && !strings.Contains(params, "q=0.") {
				return false
			}
			return true
		}
	}
	return false
}

func matchesETag(ifNoneMatch, etag string) bool {
	if ifNoneMatch == "" {
		return false
	}
	for _, part := range strings.Split(ifNoneMatch, ",") {
		p := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(part), "W/"))
		if p == etag || p == "*" {
			return true
		}
	}
	return false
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
