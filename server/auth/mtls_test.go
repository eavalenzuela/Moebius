package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

// makeCAAndLeaf builds a self-signed CA and a leaf cert signed by it, returning
// a pool trusting the CA and the leaf's PEM encoding — enough to exercise the
// X-Client-Cert header path without a database.
func makeCAAndLeaf(t *testing.T, leafCN string) (caPool *x509.CertPool, leafPEM string) {
	t.Helper()

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("ca key: %v", err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("ca cert: %v", err)
	}
	caCert, _ := x509.ParseCertificate(caDER)

	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("leaf key: %v", err)
	}
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: leafCN},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("leaf cert: %v", err)
	}
	leafBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER})

	pool := x509.NewCertPool()
	pool.AddCert(caCert)
	return pool, string(leafBytes)
}

// TestCertFromHeader_ValidCertAuthenticates confirms a chain-valid forwarded
// cert is accepted by the header path — establishing that the header in
// TestHandler_DirectModeIgnoresHeader WOULD authenticate if the fallback were on.
func TestCertFromHeader_ValidCertAuthenticates(t *testing.T) {
	pool, leafPEM := makeCAAndLeaf(t, "dev_headertest")
	m := NewMTLSMiddleware(nil, nil, pool, true)

	req := httptest.NewRequest(http.MethodPost, "/v1/agents/checkin", http.NoBody)
	req.Header.Set(clientCertHeader, url.QueryEscape(leafPEM)) // proxies URL-encode the PEM

	cert, err := m.certFromHeader(req)
	if err != nil {
		t.Fatalf("valid forwarded cert should verify, got %v", err)
	}
	if cert == nil || cert.Subject.CommonName != "dev_headertest" {
		t.Fatalf("expected leaf cert with CN dev_headertest, got %v", cert)
	}
}

// TestHandler_DirectModeIgnoresHeader is the regression guard for the fix: in
// direct mode (allowHeaderFallback=false) the middleware must NOT consult the
// X-Client-Cert header even when it carries a chain-valid cert. The request has
// no TLS peer cert, so identity must come out empty → 401, and the inner handler
// must never run. A nil pool proves the DB-backed path is never reached (if the
// gate leaked, the old code would parse the cert and dereference the nil pool).
func TestHandler_DirectModeIgnoresHeader(t *testing.T) {
	pool, leafPEM := makeCAAndLeaf(t, "dev_headertest")
	m := NewMTLSMiddleware(nil, nil, pool, false) // direct mode; 401 path never touches log

	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("direct mode reached the cert/DB path (gate leaked): %v", r)
		}
	}()

	nextCalled := false
	h := m.Handler(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		nextCalled = true
	}))

	req := httptest.NewRequest(http.MethodPost, "/v1/agents/checkin", http.NoBody)
	req.Header.Set(clientCertHeader, url.QueryEscape(leafPEM)) // would authenticate in passthrough
	req.TLS = nil                                              // no direct-TLS client cert
	rec := httptest.NewRecorder()

	h.ServeHTTP(rec, req)

	if nextCalled {
		t.Fatal("inner handler ran: direct mode honored a forwarded cert header")
	}
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 in direct mode with header-only cert, got %d", rec.Code)
	}
}

func TestContextHelpers(t *testing.T) {
	ctx := context.Background()
	ctx = context.WithValue(ctx, ContextKeyAgentID, "dev_abc123")
	ctx = context.WithValue(ctx, ContextKeyTenantID, "ten_xyz789")

	if got := AgentIDFromContext(ctx); got != "dev_abc123" {
		t.Errorf("AgentIDFromContext = %q, want %q", got, "dev_abc123")
	}
	if got := TenantIDFromContext(ctx); got != "ten_xyz789" {
		t.Errorf("TenantIDFromContext = %q, want %q", got, "ten_xyz789")
	}
}

func TestContextHelpers_Empty(t *testing.T) {
	ctx := context.Background()
	if got := AgentIDFromContext(ctx); got != "" {
		t.Errorf("AgentIDFromContext = %q, want empty", got)
	}
	if got := TenantIDFromContext(ctx); got != "" {
		t.Errorf("TenantIDFromContext = %q, want empty", got)
	}
}
