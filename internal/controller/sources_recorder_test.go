package controller

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RedHatInsights/cloud-connector/internal/config"
	"github.com/RedHatInsights/cloud-connector/internal/domain"
)

type staticToken string

func (s staticToken) Token(context.Context) (string, error) {
	return string(s), nil
}

var errTokenUnavailable = errors.New("token unavailable")

type errToken struct{}

func (errToken) Token(context.Context) (string, error) {
	return "", errTokenUnavailable
}

func TestSourcesRequestSendsIdentityHeader(t *testing.T) {
	var gotAuth, gotIdentity string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotIdentity = r.Header.Get("x-rh-identity")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)

	recorder := &SourcesRecorderImpl{
		config:     &config.Config{SourcesHttpClientTimeout: time.Second},
		httpClient: server.Client(),
	}

	resp, err := recorder.do(context.Background(), domain.Identity("host-identity"), "req-1", http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}

	if gotIdentity != "host-identity" {
		t.Fatalf("identity header = %q", gotIdentity)
	}
	if gotAuth != "" {
		t.Fatalf("authorization header = %q", gotAuth)
	}
}

func TestSourcesRequestAddsBearerToken(t *testing.T) {
	var gotAuth, gotIdentity string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotIdentity = r.Header.Get("x-rh-identity")
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(server.Close)

	recorder := &SourcesRecorderImpl{
		config:     &config.Config{SourcesHttpClientTimeout: time.Second},
		httpClient: server.Client(),
		tokens:     staticToken("test-token"),
	}

	resp, err := recorder.do(context.Background(), domain.Identity("host-identity"), "req-1", http.MethodPost, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}

	if gotIdentity != "host-identity" {
		t.Fatalf("identity header = %q", gotIdentity)
	}
	if gotAuth != "Bearer test-token" {
		t.Fatalf("authorization header = %q", gotAuth)
	}
}

func TestSourcesRequestReturnsTokenError(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)

	recorder := &SourcesRecorderImpl{
		config:     &config.Config{SourcesHttpClientTimeout: time.Second},
		httpClient: server.Client(),
		tokens:     errToken{},
	}

	_, err := recorder.do(context.Background(), domain.Identity("host-identity"), "req-1", http.MethodGet, server.URL, nil)
	if !errors.Is(err, errTokenUnavailable) {
		t.Fatalf("error = %v", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("sources endpoint calls = %d", calls.Load())
	}
}

func TestClientCredentialsTokenProvider(t *testing.T) {
	var calls atomic.Int32
	var gotID, gotSecret, gotGrant string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if err := r.ParseForm(); err != nil {
			t.Errorf("parse form: %v", err)
		}
		gotID = r.Form.Get("client_id")
		gotSecret = r.Form.Get("client_secret")
		gotGrant = r.Form.Get("grant_type")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"issued-token","expires_in":3600}`))
	}))
	t.Cleanup(server.Close)

	provider, err := newClientCredentialsTokenProvider("cloud-connector", "secret-value", server.URL+"/token")
	if err != nil {
		t.Fatal(err)
	}
	provider.httpClient = server.Client()

	first, err := provider.Token(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	second, err := provider.Token(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	if first != "issued-token" || second != "issued-token" {
		t.Fatalf("tokens = %q, %q", first, second)
	}
	if calls.Load() != 1 {
		t.Fatalf("token endpoint calls = %d", calls.Load())
	}
	if gotID != "cloud-connector" || gotSecret != "secret-value" || gotGrant != "client_credentials" {
		t.Fatalf("form = id:%q secret:%q grant:%q", gotID, gotSecret, gotGrant)
	}
}

func TestClientCredentialsTokenProviderRejectsIncompleteConfig(t *testing.T) {
	if _, err := newClientCredentialsTokenProvider("", "secret", "https://sso.example/token"); err == nil {
		t.Fatal("expected missing client id to fail")
	}
	if _, err := newClientCredentialsTokenProvider("client", "secret", "/protocol/openid-connect/token"); err == nil {
		t.Fatal("expected a relative token URL to fail")
	}
}

func TestNewSourcesRecorderRequiresCredentialsWhenAuthenticated(t *testing.T) {
	_, err := NewSourcesRecorder("sources", &config.Config{SourcesRequiresServiceAuth: true})
	if err == nil {
		t.Fatal("expected authenticated sources without credentials to fail")
	}
}

func TestNewSourcesHTTPClientUsesCACertificate(t *testing.T) {
	path, caCert, caKey := writeTestCA(t)
	client, err := newSourcesHTTPClient(path)
	if err != nil {
		t.Fatal(err)
	}

	serverKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	serverDER, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}, caCert, &serverKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}

	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	server.TLS = &tls.Config{
		Certificates: []tls.Certificate{{
			Certificate: [][]byte{serverDER},
			PrivateKey:  serverKey,
		}},
	}
	server.StartTLS()
	t.Cleanup(server.Close)

	resp, err := client.Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

func TestNewSourcesHTTPClientMissingCA(t *testing.T) {
	if _, err := newSourcesHTTPClient("/tmp/does-not-exist-sources-ca.pem"); err == nil {
		t.Fatal("expected a missing CA file to fail")
	}
}

func writeTestCA(t *testing.T) (string, *x509.Certificate, *rsa.PrivateKey) {
	t.Helper()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}

	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "sources-test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}

	file, err := os.CreateTemp(t.TempDir(), "sources-ca-*.pem")
	if err != nil {
		t.Fatal(err)
	}
	if err := pem.Encode(file, &pem.Block{Type: "CERTIFICATE", Bytes: der}); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	return file.Name(), cert, key
}
