// Package trust configures outbound runner protocol TLS.
package trust

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
)

// Config builds the outbound TLS configuration from BROKER_CA_FILE or BROKER_CA_PEM.
func Config() (*tls.Config, error) {
	pem := os.Getenv("BROKER_CA_PEM")
	if len("BROKER_CA_PEM=")+len(pem)+1 > 131072 {
		return nil, fmt.Errorf("BROKER_CA_PEM is %d bytes; Linux limits one environment string to 131072 bytes on 4 KiB pages; supply only the issuing root or use BROKER_CA_FILE", len(pem))
	}
	if file := os.Getenv("BROKER_CA_FILE"); file != "" {
		if pem != "" {
			return nil, errors.New("set only one of BROKER_CA_FILE and BROKER_CA_PEM")
		}
		raw, err := os.ReadFile(file)
		if err != nil || len(raw) == 0 {
			return nil, errors.New("BROKER_CA_FILE is unreadable or empty")
		}
		pem = string(raw)
	}
	return FromPEM(pem)
}

// FromPEM appends additional certificates to the system trust store.
func FromPEM(pem string) (*tls.Config, error) {
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if pem != "" {
		roots, err := x509.SystemCertPool()
		if err != nil || !roots.AppendCertsFromPEM([]byte(pem)) {
			return nil, errors.New("invalid broker CA certificate in BROKER_CA_FILE or BROKER_CA_PEM")
		}
		cfg.RootCAs = roots
	}
	return cfg, nil
}
