package upstream

import (
	"crypto/tls"
	"crypto/x509"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// Spotify, MusicBrainz and nearly every other service offer HTTP/2 as well.
func TestAServiceWithHTTPSAndHTTP2IsReached(t *testing.T) {
	service := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "hello")
	}))
	service.EnableHTTP2 = true
	service.StartTLS()
	defer service.Close()

	client := NewClient()
	// Trust the test's certificate, and leave everything else as it is in production.
	transport := client.Transport.(*http.Transport)
	if transport.TLSClientConfig == nil {
		transport.TLSClientConfig = &tls.Config{}
	}
	transport.TLSClientConfig.RootCAs = x509.NewCertPool()
	transport.TLSClientConfig.RootCAs.AddCert(service.Certificate())

	answer, err := Do(t.Context(), client, Call{URL: service.URL, Timeout: 10 * time.Second, MaxBody: 100})
	if err != nil {
		t.Fatal(err)
	}
	if string(answer.Body) != "hello" {
		t.Errorf("got %q", answer.Body)
	}
}
