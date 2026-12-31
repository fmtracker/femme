// Package api serves HTTP: the /v1 API, the protocols of Last.fm, ListenBrainz and OAuth, and art.
package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/fmtracker/femme/internal/app"
	"github.com/fmtracker/femme/internal/art"
	"github.com/fmtracker/femme/internal/logx"
	"github.com/fmtracker/femme/openapi"
)

// Server is the state of the HTTP server.
type Server struct {
	App *app.App

	finder    *art.Finder
	streams   streams
	fetches   fetches
	transfers transfers
	zones     zones
	// largeBodies limits the bodies over smallBody at once, from the read to the end of the request:
	// anyone can send one, and a few hundred would take all the memory of a small server.
	largeBodies app.Slots
}

const (
	// maxBody is the largest body of every route but the upload of an import.
	maxBody = 2 * 1024 * 1024
	// smallBody is what most bodies stay under. These are never refused for others.
	smallBody      = 64 * 1024
	maxLargeBodies = 32
	bodyKey        = "body"
)

// New returns the server. Its Handler is ready to use.
func New(a *app.App) *http.Server {
	s := &Server{App: a, finder: art.NewFinder(a), largeBodies: make(app.Slots, maxLargeBodies)}
	return &http.Server{
		Handler:                      s.routes(),
		DisableGeneralOptionsHandler: true,
		ReadTimeout:                  10 * time.Second,
		IdleTimeout:                  60 * time.Second,
		MaxHeaderBytes:               8192,
	}
}

func (s *Server) routes() http.Handler {
	gin.SetMode(gin.ReleaseMode)
	router := gin.New()
	router.RedirectTrailingSlash = false
	router.RedirectFixedPath = false
	router.HandleMethodNotAllowed = false
	router.Use(s.readBody, s.cors)
	router.NoRoute(func(c *gin.Context) {
		r := s.newRequest(c)
		_ = r.Fail(CodeNotFound, "no such route")
		r.send()
	})

	router.GET("/healthz", s.handle(healthz))
	router.GET("/openapi.yaml", s.handle(describe))
	s.accountRoutes(router)
	s.userRoutes(router)
	s.profileRoutes(router)
	s.pinRoutes(router)
	s.eraRoutes(router)
	s.badgeRoutes(router)
	s.milestoneRoutes(router)
	s.followRoutes(router)
	s.playlistRoutes(router)
	s.scrobbleRoutes(router)
	s.listenBrainzRoutes(router)
	s.lastfmRoutes(router)
	s.statRoutes(router)
	s.chartRoutes(router)
	s.catalogRoutes(router)
	s.discoveryRoutes(router)
	s.loveRoutes(router)
	s.correctionRoutes(router)
	s.transferRoutes(router)
	s.artRoutes(router)
	s.oauthRoutes(router)
	s.connectionRoutes(router)
	s.adminRoutes(router)
	s.siteRoutes(router)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Routes match the path as it was written, where /v1/m%65 is not /v1/me.
		r.URL.Path, r.URL.RawPath = routePath(rawPath(r)), ""
		router.ServeHTTP(w, r)
	})
}

var compressedDocument = sync.OnceValue(func() []byte {
	var buffer bytes.Buffer
	w, _ := gzip.NewWriterLevel(&buffer, gzip.BestCompression) // a level that exists
	_, _ = w.Write(openapi.Document)
	_ = w.Close()
	return buffer.Bytes()
})

func describe(r *Request) error {
	body := openapi.Document
	r.SetHeader("Vary", "Accept-Encoding")
	if accepted := r.Header("Accept-Encoding"); accepted != nil && slices.ContainsFunc(strings.Split(*accepted, ","), func(one string) bool {
		name, quality, _ := strings.Cut(strings.ReplaceAll(one, " ", ""), ";")
		return strings.EqualFold(name, "gzip") && quality != "q=0"
	}) {
		r.SetHeader("Content-Encoding", "gzip")
		body = compressedDocument()
	}
	r.Bytes(http.StatusOK, "application/yaml", body)
	return nil
}

// rawPath is the path as the client wrote it.
func rawPath(r *http.Request) string {
	target, _, _ := strings.Cut(r.RequestURI, "?")
	if !strings.HasPrefix(target, "/") { // http://host/path
		if _, rest, ok := strings.Cut(target, "://"); ok {
			if i := strings.IndexByte(rest, '/'); i >= 0 {
				return rest[i:]
			}
			return "/"
		}
	}
	return target
}

// noSegment stands for an empty last segment, which Gin would not match with a parameter.
const noSegment = "\x00"

// routePath drops up to two slashes from the end.
func routePath(path string) string {
	for range 2 {
		if len(path) > 1 {
			path = strings.TrimSuffix(path, "/")
		}
	}
	if strings.HasSuffix(path, "/") {
		path += noSegment
	}
	return path
}

func healthz(r *Request) error {
	if err := r.App.Queries().Ping(r.Ctx); err != nil {
		logx.Warn("app", "healthz: %v", err)
		return r.JSON(http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
	}
	return r.JSON(http.StatusOK, map[string]string{"status": "ok"})
}

// readBody reads the body before the handler runs. Only the upload of an import can be larger than
// 2 MB, and reads the rest itself.
func (s *Server) readBody(c *gin.Context) {
	r := s.newRequest(c)
	request := c.Request
	upload := rawPath(request) == uploadPath
	if request.ContentLength > maxBody {
		if upload {
			return
		}
		s.refuseBody(r, CodeTooLarge, "a request is at most 2 MB")
		return
	}
	var body []byte
	var err error
	large := request.ContentLength > smallBody
	if !large { // or it does not say
		body, err = io.ReadAll(io.LimitReader(request.Body, smallBody+1))
		large = len(body) > smallBody
	}
	if err == nil && large {
		// No GET has a use for one, and some last for as long as the client stays.
		if request.Method == http.MethodGet || request.Method == http.MethodHead {
			s.refuseBody(r, CodeTooLarge, "a GET request takes at most 64 KB")
			return
		}
		select {
		case s.largeBodies <- struct{}{}:
			defer s.largeBodies.Post()
		default: // Waiting would hold the connection's buffers.
			r.SetHeader("Retry-After", "10")
			s.refuseBody(r, CodeUnavailable, "too many large requests at once, try again later")
			return
		}
		body, err = readLarge(body, request)
	}
	if err != nil {
		panic(http.ErrAbortHandler) // cut off, malformed or too slow: there is nobody to answer
	}
	if len(body) > maxBody {
		r.status, r.body = http.StatusRequestEntityTooLarge, []byte("Request body is too big")
		r.SetHeader("Connection", "Close")
		r.send()
		c.Abort()
		return
	}
	request.Body = io.NopCloser(bytes.NewReader(body))
	c.Set(bodyKey, body)
	c.Next()
}

// readLarge reads what follows start, which was read before, up to one byte more than allowed.
func readLarge(start []byte, request *http.Request) ([]byte, error) {
	all := bytes.NewBuffer(start)
	if rest := int(request.ContentLength) - len(start); rest > 0 {
		all.Grow(rest + bytes.MinRead) // once, not by doubling
	}
	_, err := all.ReadFrom(io.LimitReader(request.Body, int64(maxBody+1-len(start))))
	return all.Bytes(), err
}

// refuseBody answers without keeping the body.
func (s *Server) refuseBody(r *Request, code Code, message string) {
	// After "Connection: close" Go closes at once, and what was not read by then resets the connection: a
	// client that still sends would lose the answer. One that expects a 100 has sent nothing yet.
	if request := r.gin.Request; request.ContentLength <= maxBody && request.Header.Get("Expect") == "" {
		_, _ = io.CopyN(io.Discard, request.Body, maxBody)
	}
	// This runs before cors, and a browser hides an answer without its header.
	if origin := s.App.Config.CORSOrigin; origin != "" {
		r.SetHeader("Access-Control-Allow-Origin", origin)
	}
	_ = r.Fail(code, "%s", message)
	r.send()
	r.gin.Abort()
}

// cors answers preflights and names the origins that may read the answers.
func (s *Server) cors(c *gin.Context) {
	allowed := strings.TrimSpace(s.App.Config.CORSOrigin)
	origins := c.Request.Header["Origin"]
	if s.App.Config.CORSOrigin == "" || len(origins) == 0 {
		return
	}
	origin := "*"
	if allowed != "*" {
		origin = origins[0]
		if !slices.ContainsFunc(strings.Split(allowed, ","), func(one string) bool { return strings.TrimSpace(one) == origin }) {
			return
		}
	}
	r := s.newRequest(c)
	r.SetHeader("Access-Control-Allow-Origin", origin)
	if mode := r.Header("Sec-Fetch-Mode"); c.Request.Method != http.MethodOptions || mode == nil || *mode != "cors" {
		return
	}
	r.SetHeader("Access-Control-Allow-Headers", "Authorization, Content-Type, If-None-Match, X-Api-Key")
	r.SetHeader("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE")
	r.SetHeader("Access-Control-Max-Age", "86400")
	r.Status(http.StatusNoContent)
	r.send()
	c.Abort()
}

// openListener opens the address and no other: for "tcp", Go takes 0.0.0.0 to mean every IPv6 address too.
func openListener(ctx context.Context, address netip.AddrPort) (net.Listener, error) {
	network := "tcp"
	if address.Addr().Is4() {
		network = "tcp4"
	}
	var config net.ListenConfig
	return config.Listen(ctx, network, address.String())
}

// Listen serves until it fails.
func Listen(ctx context.Context, a *app.App) error {
	listener, err := openListener(ctx, a.Config.Listen)
	if err != nil {
		return err
	}
	logx.Info("", "listening on %s", listener.Addr())
	return New(a).Serve(listener)
}
