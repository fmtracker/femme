package api

import (
	"io"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/fmtracker/femme/internal/apptest"
	"github.com/fmtracker/femme/internal/config"
)

// A stream has no length and no chunks, which no handler of net/http can answer with.
func TestAStreamIsNotFramed(t *testing.T) {
	a := apptest.Start(t, func(c *config.Config) { c.CORSOrigin = "https://site.example" })
	a.User("ada")
	a.Exec("insert into settings (key, value) values ('streams_per_address', '1')")
	server := httptest.NewServer(New(a.App).Handler)
	defer server.Close()
	open := func() net.Conn {
		conn, err := net.Dial("tcp", server.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		if _, err := io.WriteString(conn, "GET /v1/users/ada/now-playing HTTP/1.1\r\nHost: x\r\nOrigin: https://site.example\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
		_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		return conn
	}
	expose := "Access-Control-Expose-Headers: ETag, Retry-After, X-RateLimit-Limit, X-RateLimit-Remaining, X-RateLimit-Reset-In\r\n"
	want := "HTTP/1.1 200 \r\nContent-Type: text/event-stream; charset=UTF-8\r\nAccess-Control-Allow-Origin: https://site.example\r\n" + expose +
		"X-RateLimit-Limit: 120\r\nX-RateLimit-Remaining: 119\r\nX-RateLimit-Reset-In: 60\r\n" +
		"X-Accel-Buffering: no\r\nCache-Control: no-cache\r\nConnection: keep-alive\r\n\r\nevent: now_playing\ndata: null\n\n"
	first := open()
	got := make([]byte, len(want))
	if _, err := io.ReadFull(first, got); err != nil || string(got) != want {
		t.Fatalf("got %q, %v", got, err)
	}

	refused := open()
	head := make([]byte, 4096)
	n, err := refused.Read(head)
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"HTTP/1.1 429 ", "\r\nX-Accel-Buffering: no\r\n", "\r\nRetry-After: 60\r\n", "too many open streams, try again later"} {
		if !strings.Contains(string(head[:n]), part) {
			t.Errorf("%q is not in %q", part, head[:n])
		}
	}
	// The stream says nothing more while nothing changes, and is still open.
	_ = first.SetReadDeadline(time.Now().Add(1500 * time.Millisecond))
	if n, err := first.Read(head); n != 0 || err == io.EOF {
		t.Errorf("read %q, %v", head[:n], err)
	}
}
