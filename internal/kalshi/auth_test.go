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
	"strings"
	"testing"
	"time"
)

func TestRSASignerRoundTrip(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	s, err := NewSignerFromPEM("kid", pemBytes)
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return time.UnixMilli(1760800000000) }
	h, err := s.Headers("get", "/trade-api/v2/portfolio/balance?x=1")
	if err != nil {
		t.Fatal(err)
	}
	if h["KALSHI-ACCESS-TIMESTAMP"] != "1760800000000" || h["KALSHI-ACCESS-KEY"] != "kid" {
		t.Fatalf("bad headers: %v", h)
	}
	sig, _ := base64.StdEncoding.DecodeString(h["KALSHI-ACCESS-SIGNATURE"])
	msg := "1760800000000GET/trade-api/v2/portfolio/balance" // query stripped, method upper-cased
	d := sha256.Sum256([]byte(msg))
	if err := rsa.VerifyPSS(&key.PublicKey, crypto.SHA256, d[:], sig, &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash}); err != nil {
		t.Fatalf("signature does not verify: %v", err)
	}
}

func TestEd25519Signer(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	der, _ := x509.MarshalPKCS8PrivateKey(priv)
	s, err := NewSignerFromPEM("kid", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	if err != nil {
		t.Fatal(err)
	}
	if s.Algorithm() != "ed25519" {
		t.Fatal("expected ed25519")
	}
	h, _ := s.Headers("GET", "/trade-api/ws/v2")
	sig, _ := base64.StdEncoding.DecodeString(h["KALSHI-ACCESS-SIGNATURE"])
	msg := h["KALSHI-ACCESS-TIMESTAMP"] + "GET/trade-api/ws/v2"
	if !ed25519.Verify(pub, []byte(msg), sig) {
		t.Fatal("ed25519 signature does not verify")
	}
	if !strings.HasPrefix(h["KALSHI-ACCESS-TIMESTAMP"], "17") {
		t.Fatalf("timestamp not in ms: %s", h["KALSHI-ACCESS-TIMESTAMP"])
	}
}
