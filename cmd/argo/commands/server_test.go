package commands

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/argoproj/argo-workflows/v4/server/auth"
)

func TestDefaultSecureMode(t *testing.T) {
	// Secure mode by default
	cmd := NewServerCommand()
	assert.Equal(t, "true", cmd.Flag("secure").Value.String())
}

func TestResolveTokenReviewCacheTTL(t *testing.T) {
	cmd := NewServerCommand()
	assert.Equal(t, auth.DefaultTokenReviewCacheTTL.String(), cmd.Flag(tokenReviewCacheTTLFlag).DefValue)

	t.Run("default", func(t *testing.T) {
		ttl, err := resolveTokenReviewCacheTTL(cmd, auth.DefaultTokenReviewCacheTTL)
		require.NoError(t, err)
		assert.Equal(t, auth.DefaultTokenReviewCacheTTL, ttl)
	})
	t.Run("environment variable", func(t *testing.T) {
		t.Setenv(tokenReviewCacheTTLEnv, "5m")
		ttl, err := resolveTokenReviewCacheTTL(cmd, auth.DefaultTokenReviewCacheTTL)
		require.NoError(t, err)
		assert.Equal(t, 5*time.Minute, ttl)
	})
	t.Run("environment variable disables the cache", func(t *testing.T) {
		t.Setenv(tokenReviewCacheTTLEnv, "0")
		ttl, err := resolveTokenReviewCacheTTL(cmd, auth.DefaultTokenReviewCacheTTL)
		require.NoError(t, err)
		assert.Equal(t, time.Duration(0), ttl)
	})
	t.Run("flag overrides the environment variable", func(t *testing.T) {
		t.Setenv(tokenReviewCacheTTLEnv, "5m")
		set := NewServerCommand()
		require.NoError(t, set.Flags().Set(tokenReviewCacheTTLFlag, "0"))
		ttl, err := resolveTokenReviewCacheTTL(set, 0)
		require.NoError(t, err)
		assert.Equal(t, time.Duration(0), ttl)
	})
	t.Run("invalid environment variable", func(t *testing.T) {
		t.Setenv(tokenReviewCacheTTLEnv, "soon")
		_, err := resolveTokenReviewCacheTTL(cmd, auth.DefaultTokenReviewCacheTTL)
		require.EqualError(t, err, "ARGO_SERVER_TOKEN_REVIEW_CACHE_TTL must be a duration such as 1m: \"soon\"")
	})
	t.Run("negative flag", func(t *testing.T) {
		set := NewServerCommand()
		require.NoError(t, set.Flags().Set(tokenReviewCacheTTLFlag, "-1s"))
		_, err := resolveTokenReviewCacheTTL(set, -time.Second)
		require.EqualError(t, err, "--token-review-cache-ttl must not be negative")
	})
}
