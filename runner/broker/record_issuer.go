package broker

import (
	"bytes"
	"crypto/ed25519"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"time"

	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
	jose "github.com/go-jose/go-jose/v4"
)

// NewRecordIssuer is the dedicated-pool pilot issuer. Deploy it separately
// from the broker. Only an independent approval pipeline writes the manifest.
// The request is a lookup key, never the authority for the signed identity.
func NewRecordIssuer(endpoint, audience, kid string, key ed25519.PrivateKey, approved []byte, tokenFile string) (http.Handler, error) {
	invalid := errors.New("invalid issuer configuration or approval manifest")
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.Path == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || audience == "" || len(audience) > maxIdentityAudience || !identityKeyIDPattern.MatchString(kid) || len(key) != ed25519.PrivateKeySize || tokenFile == "" {
		return nil, invalid
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.EdDSA, Key: key}, (&jose.SignerOptions{}).WithHeader(jose.HeaderKey("kid"), kid))
	if err != nil {
		return nil, invalid
	}
	auth := &IdentityVerifier{tokenFile: tokenFile}
	if _, err = auth.bearer(); err != nil {
		return nil, invalid
	}
	var manifest []struct {
		Expires time.Time       `json:"expires"`
		Request json.RawMessage `json:"request"`
	}
	dec := json.NewDecoder(bytes.NewReader(approved))
	dec.DisallowUnknownFields()
	if dec.Decode(&manifest) != nil || dec.Decode(new(any)) != io.EOF || len(manifest) == 0 {
		return nil, invalid
	}
	type record struct {
		request identityRequest
		until   time.Time
	}
	records := make(map[identityRequest]record, len(manifest))
	hexDigest := regexp.MustCompile(`^[a-f0-9]{64}$`)
	for _, entry := range manifest {
		var req identityRequest
		if !exactIdentityJSON(entry.Request, &req, false) || req.Challenge != "" || !hexDigest.MatchString(req.Digest) || req.Workflow.UID == "" || req.Workflow.Name == "" || req.Workflow.Namespace != req.Namespace || req.Namespace == "" || req.Pool == "" || req.Node == "" || req.Operation == "" || req.Retry < 0 || entry.Expires.IsZero() {
			return nil, invalid
		}
		if _, ok := records[req]; ok {
			return nil, invalid
		}
		records[req] = record{req, entry.Expires}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.TLS == nil || r.Method != http.MethodPost || r.URL.Path != u.Path || r.URL.RawQuery != "" {
			w.WriteHeader(404)
			return
		}
		token, err := auth.bearer()
		if err != nil {
			w.WriteHeader(503)
			return
		}
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			w.WriteHeader(403)
			return
		}
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxIdentityResponseBytes))
		var req identityRequest
		if err != nil || !exactIdentityJSON(raw, &req, false) || !hexDigest.MatchString(req.Challenge) {
			w.WriteHeader(400)
			return
		}
		challenge := req.Challenge
		req.Challenge = ""
		rec, ok := records[req]
		now := time.Now().Unix()
		until := min(now+60, rec.until.Unix())
		if !ok || until <= now {
			w.WriteHeader(403)
			return
		}
		a := rec.request
		payload, err := json.Marshal(identityClaims{Issuer: endpoint, Audience: audience, IssuedAt: now, ExpiresAt: until, Nonce: api.RandomHex(32), Challenge: challenge, Namespace: a.Namespace, Pool: a.Pool, Workflow: a.Workflow, Node: a.Node, Retry: a.Retry, Operation: a.Operation, Digest: a.Digest, ServiceAccount: a.ServiceAccount, Template: a.Template, Creator: a.Creator})
		if err != nil {
			w.WriteHeader(503)
			return
		}
		signed, err := signer.Sign(payload)
		if err != nil {
			w.WriteHeader(503)
			return
		}
		compact, err := signed.CompactSerialize()
		if err != nil {
			w.WriteHeader(503)
			return
		}
		reply(w, 200, map[string]string{"assertion": compact})
	}), nil
}
