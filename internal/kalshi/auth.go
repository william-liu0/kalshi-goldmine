package kalshi

import (
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Signer produces the three KALSHI-ACCESS-* headers.
//
// Recipe (docs.kalshi.com/getting_started/api_keys, verified 2026-10-18):
//
//	ts   = unix milliseconds as a string
//	msg  = ts + METHOD + path            // path = "/trade-api/v2/..." with NO query string
//	RSA:     sig = RSA-PSS-SHA256(msg), MGF1-SHA256, salt length = digest length (32)
//	Ed25519: sig = Ed25519(msg)          // raw RFC 8032 over the message bytes
//	header KALSHI-ACCESS-SIGNATURE = base64(sig)
//
// Ed25519 keys (PKCS#8 "PRIVATE KEY") are Kalshi's default since 2026-10-01;
// RSA-2048 (PKCS#1 "RSA PRIVATE KEY") still works. For the WebSocket upgrade
// sign "GET" + "/trade-api/ws/v2".
type Signer struct {
	KeyID  string
	rsaKey *rsa.PrivateKey
	edKey  ed25519.PrivateKey
	now    func() time.Time
}

// Algorithm reports "rsa-pss" or "ed25519".
func (s *Signer) Algorithm() string {
	if s.edKey != nil {
		return "ed25519"
	}
	return "rsa-pss"
}

// LoadSigner reads a PEM private key (PKCS#1 "RSA PRIVATE KEY" or PKCS#8
// "PRIVATE KEY", as downloaded from the Kalshi API-keys page).
func LoadSigner(keyID, pemPath string) (*Signer, error) {
	if keyID == "" {
		return nil, errors.New("kalshi: empty API key id")
	}
	raw, err := os.ReadFile(pemPath)
	if err != nil {
		return nil, fmt.Errorf("kalshi: read private key: %w", err)
	}
	return NewSignerFromPEM(keyID, raw)
}

// NewSignerFromPEM builds a Signer from PEM bytes.
func NewSignerFromPEM(keyID string, pemBytes []byte) (*Signer, error) {
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return nil, errors.New("kalshi: no PEM block found in private key")
	}
	s := &Signer{KeyID: keyID, now: time.Now}
	switch block.Type {
	case "RSA PRIVATE KEY":
		k, err := x509.ParsePKCS1PrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("kalshi: parse PKCS#1 key: %w", err)
		}
		s.rsaKey = k
	case "PRIVATE KEY":
		k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("kalshi: parse PKCS#8 key: %w", err)
		}
		switch kk := k.(type) {
		case *rsa.PrivateKey:
			s.rsaKey = kk
		case ed25519.PrivateKey:
			s.edKey = kk
		default:
			return nil, fmt.Errorf("kalshi: unsupported PKCS#8 key type %T", k)
		}
	default:
		return nil, fmt.Errorf("kalshi: unsupported PEM block type %q", block.Type)
	}
	return s, nil
}

// Headers returns the auth headers for one request. path must be the full
// request path including the /trade-api/v2 prefix and excluding any query.
func (s *Signer) Headers(method, path string) (map[string]string, error) {
	if i := strings.IndexByte(path, '?'); i >= 0 {
		path = path[:i]
	}
	ts := strconv.FormatInt(s.now().UnixMilli(), 10)
	msg := ts + strings.ToUpper(method) + path
	var sig []byte
	if s.edKey != nil {
		sig = ed25519.Sign(s.edKey, []byte(msg))
	} else {
		digest := sha256.Sum256([]byte(msg))
		var err error
		sig, err = rsa.SignPSS(rand.Reader, s.rsaKey, crypto.SHA256, digest[:], &rsa.PSSOptions{
			SaltLength: rsa.PSSSaltLengthEqualsHash,
			Hash:       crypto.SHA256,
		})
		if err != nil {
			return nil, fmt.Errorf("kalshi: sign: %w", err)
		}
	}
	return map[string]string{
		"KALSHI-ACCESS-KEY":       s.KeyID,
		"KALSHI-ACCESS-SIGNATURE": base64.StdEncoding.EncodeToString(sig),
		"KALSHI-ACCESS-TIMESTAMP": ts,
	}, nil
}
