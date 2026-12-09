package broker

import (
	"errors"
	"net/http"
	"strings"
	"time"
)

// serveAdminTokens is reached only after serveAdmin checks the route's scope.
func (s *Server) serveAdminTokens(w http.ResponseWriter, r *http.Request, rest string) {
	ctx := r.Context()
	switch r.Method {
	case http.MethodGet:
		list, err := s.OutstandingTokens(ctx)
		if err != nil {
			writeError(w, err)
			return
		}
		reply(w, http.StatusOK, list)
	case http.MethodPost:
		var in struct {
			TTL string `json:"ttl"`
		}
		if !decode(w, r, &in) {
			http.Error(w, "expected a join token TTL", 400)
			return
		}
		ttl, err := time.ParseDuration(in.TTL)
		if err != nil || ttl < time.Second || ttl > time.Hour {
			http.Error(w, "join token TTL must be between one second and one hour", 400)
			return
		}
		token, err := s.Mint(ctx, ttl)
		if err != nil {
			writeError(w, err)
			return
		}
		reply(w, http.StatusCreated, token)
	case http.MethodDelete:
		id := strings.TrimPrefix(rest, "tokens/")
		if err := s.RevokeToken(ctx, id); errors.Is(err, errNotFound) {
			http.NotFound(w, r)
			return
		} else if err != nil {
			writeError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
