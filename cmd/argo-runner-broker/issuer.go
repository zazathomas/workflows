package main

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"os"

	"github.com/argoproj/argo-workflows/v4/runner/broker"
)

// The issuer role uses only its own files, never broker or Kubernetes credentials.
func runIssuer(ctx context.Context, path string) error {
	var cfg struct{ Endpoint, Audience, KeyID, SigningKeyFile, ApprovalsFile, TokenFile, TLSCert, TLSKey string }
	invalid := errors.New("issuer requires configuration, Ed25519 PKCS8 key, approval file, bearer file and TLS files")
	raw, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(raw, &cfg) != nil || cfg.TLSCert == "" || cfg.TLSKey == "" {
		return invalid
	}
	raw, err = os.ReadFile(cfg.SigningKeyFile)
	if err != nil {
		return invalid
	}
	block, _ := pem.Decode(raw)
	if block == nil || block.Type != "PRIVATE KEY" {
		return invalid
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	key, ok := parsed.(ed25519.PrivateKey)
	if err != nil || !ok {
		return invalid
	}
	records, err := os.ReadFile(cfg.ApprovalsFile)
	if err != nil {
		return invalid
	}
	h, err := broker.NewRecordIssuer(cfg.Endpoint, cfg.Audience, cfg.KeyID, key, records, cfg.TokenFile)
	if err != nil {
		return err
	}
	return serve(ctx, ":8443", h, cfg.TLSCert, cfg.TLSKey)
}
