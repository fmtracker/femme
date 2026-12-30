package apptest

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Route is a canned answer.
type Route struct {
	// Match matches when the raw request target contains this.
	Match string
	// Status is 200 when it is 0, Body {} when it is empty and ContentType application/json. {url} in
	// Body becomes the address of the Upstream.
	Status            int
	ContentType, Body string
	// Times is how many requests this route answers before later routes take over; 0 is no limit.
	Times      int
	RetryAfter string
	// Hold keeps the answer back until it is closed.
	Hold <-chan struct{}
}

// Seen is a request that arrived.
type Seen struct {
	Target, UserAgent, Body string
	At                      time.Time
}

// Upstream stands in for the HTTP services we call. A request no route matches is a 404.
type Upstream struct {
	URL string

	mutex    sync.Mutex
	routes   []Route
	used     []int
	requests []Seen
}

// StartUpstream serves until the test ends.
func StartUpstream(t testing.TB, routes ...Route) *Upstream {
	u := &Upstream{routes: routes, used: make([]int, len(routes))}
	server := httptest.NewServer(u)
	t.Cleanup(server.Close)
	u.URL = server.URL
	return u
}

func (u *Upstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	route := u.take(Seen{Target: r.RequestURI, UserAgent: r.UserAgent(), Body: string(body), At: time.Now()})
	if route.Hold != nil {
		<-route.Hold
	}
	if route.ContentType == "" {
		route.ContentType = "application/json"
	}
	w.Header().Set("Content-Type", route.ContentType)
	if route.RetryAfter != "" {
		w.Header().Set("Retry-After", route.RetryAfter)
	}
	if route.Status != 0 {
		w.WriteHeader(route.Status)
	}
	if route.Body == "" {
		route.Body = "{}"
	}
	_, _ = io.WriteString(w, strings.ReplaceAll(route.Body, "{url}", "http://"+r.Host))
}

func (u *Upstream) take(seen Seen) Route {
	u.mutex.Lock()
	defer u.mutex.Unlock()
	u.requests = append(u.requests, seen)
	for i, route := range u.routes {
		if strings.Contains(seen.Target, route.Match) && (route.Times == 0 || u.used[i] < route.Times) {
			u.used[i]++
			return route
		}
	}
	return Route{Status: http.StatusNotFound}
}

// Requests are those that arrived so far.
func (u *Upstream) Requests() []Seen {
	u.mutex.Lock()
	defer u.mutex.Unlock()
	return slices.Clone(u.requests)
}

// Count is how many requests contained match.
func (u *Upstream) Count(match string) int {
	n := 0
	for _, seen := range u.Requests() {
		if strings.Contains(seen.Target, match) {
			n++
		}
	}
	return n
}
