package api

import (
	"context"
	"encoding/json/v2"
	"errors"
	"math"
	"net"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/db"
	"github.com/fmtracker/femme/internal/live"
	"github.com/fmtracker/femme/internal/profiles"
	"github.com/fmtracker/femme/internal/stats"
)

type streams = live.Live

// zones are the time zones PostgreSQL knows, read once: its view opens the file of every one.
type zones struct {
	mu    sync.Mutex
	names []string
}

func (z *zones) knows(ctx context.Context, q *db.Queries, name string) (bool, error) {
	z.mu.Lock()
	defer z.mu.Unlock()
	if z.names == nil {
		names, err := q.APIStatsZones(ctx)
		if err != nil {
			return false, err
		}
		z.names = names
	}
	return slices.Contains(z.names, name), nil
}

func (s *Server) statRoutes(router gin.IRoutes) {
	router.GET("/v1/users/:username", s.handle(showProfile))
	router.GET("/v1/users/:username/now-playing", s.handle(streamNowPlaying))
	router.GET("/v1/users/:username/stats/summary", s.handle(statsSummary))
	router.GET("/v1/users/:username/stats/activity", s.handle(statsActivity))
	router.GET("/v1/users/:username/top/:kind", s.handle(statsTop))
}

// statsRange reads the `from`, `to` and `tz` parameters. It answers 400 itself and returns nil when
// they are wrong.
func statsRange(r *Request) (*stats.Range, error) {
	query, err := r.Query()
	if err != nil {
		return nil, err
	}
	from, ok := timeParam(query.Ptr("from"))
	if !ok {
		return nil, r.Fail(CodeInvalidRequest, "from is a Unix time in seconds")
	}
	to, ok := timeParam(query.Ptr("to"))
	if !ok {
		return nil, r.Fail(CodeInvalidRequest, "to is a Unix time in seconds")
	}
	span := &stats.Range{From: from, To: to, TZ: "UTC"}
	tz, given := query.Get("tz")
	if !given || tz == span.TZ {
		return span, nil
	}
	known, err := r.zones.knows(r.Ctx, r.App.Queries(), tz)
	if err != nil {
		return nil, err
	}
	if !known {
		return nil, r.Fail(CodeInvalidRequest, "tz is an IANA time zone name")
	}
	span.TZ = tz
	return span, nil
}

type profileWidget struct {
	Color      string `json:"color"`
	Visualizer string `json:"visualizer"`
	Background string `json:"background"`
	Cover      bool   `json:"cover"`
	Client     bool   `json:"client"`
}

type profileConnection struct {
	Service string  `json:"service"`
	Name    string  `json:"name"`
	URL     *string `json:"url"`
}

type profileYou struct {
	Follows    bool `json:"follows"`
	FollowedBy bool `json:"followed_by"`
}

type profileTheme struct {
	profiles.Theme
	// By is who made it, when that is someone else.
	By *string `json:"by"`
}

type profileJSON struct {
	Username    string  `json:"username"`
	DisplayName *string `json:"display_name"`
	Avatar      *string `json:"avatar"`
	Banner      *string `json:"banner"`
	Background  *string `json:"background"`
	Blur        bool    `json:"background_blur"`
	About       *string `json:"about"`
	AccentColor *string `json:"accent_color"`
	// AccentFrom is where an accent that changes by itself comes from. Whoever shows the profile reads it off the covers.
	AccentFrom *string       `json:"accent_from"`
	Country    *string       `json:"country"`
	Widget     profileWidget `json:"widget"`
	// Layout is null for the standard one.
	Layout               *[]profiles.Placed  `json:"layout"`
	Theme                profileTheme        `json:"theme"`
	Connections          []profileConnection `json:"connections"`
	CreatedAt            int64               `json:"created_at"`
	Plays                int64               `json:"plays"`
	ListeningMs          int64               `json:"listening_ms"`
	UnknownDurationPlays int64               `json:"unknown_duration_plays"`
	Followers            int64               `json:"followers"`
	Following            int64               `json:"following"`
	You                  *profileYou         `json:"you"`
	NowPlaying           *live.NowPlaying    `json:"now_playing"`
	LastPlayed           *live.NowPlaying    `json:"last_played"`
	FirstPlayAt          *int64              `json:"first_play_at,omitzero"`
}

func showProfile(r *Request) error {
	user, err := loadVisibleUser(r)
	if err != nil || user == nil {
		return err
	}
	q := r.App.Queries()
	totals, err := stats.Totals(r.Ctx, q, user.ID, stats.Range{})
	if err != nil {
		return err
	}
	current, err := live.Current(r.Ctx, q, []int64{user.ID})
	if err != nil {
		return err
	}
	last, err := live.Last(r.Ctx, q, []int64{user.ID})
	if err != nil {
		return err
	}
	look, err := q.APIStatsLook(r.Ctx, user.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return r.Fail(CodeNotFound, "no such user")
	}
	if err != nil {
		return err
	}
	shown, err := q.APIStatsConnections(r.Ctx, user.ID)
	if err != nil {
		return err
	}
	caller, err := r.Identify("Bearer")
	if err != nil {
		return err
	}
	theme := profileTheme{Theme: profiles.StandardTheme, By: look.ThemeBy}
	if look.Theme != nil {
		if err := json.Unmarshal(look.Theme, &theme.Theme); err != nil {
			return err
		}
	}
	viewerID, owner := viewer(caller), isOwner(*user, caller)
	circle, err := q.APIStatsCircle(r.Ctx, db.APIStatsCircleParams{UserID: user.ID, Viewer: viewerID})
	if err != nil {
		return err
	}
	layout, err := profiles.LayoutFor(look.Layout, owner)
	if err != nil {
		return err
	}
	if !owner {
		hidden, err := hides(r.Ctx, q, user.ID, "about")
		if err != nil {
			return err
		}
		if hidden {
			look.About = nil
		}
	}
	var you *profileYou
	if viewerID != nil && !owner {
		you = &profileYou{Follows: circle.Follows, FollowedBy: circle.FollowedBy}
	}
	return r.JSON(http.StatusOK, profileJSON{
		Username:    user.Username,
		DisplayName: look.DisplayName,
		Avatar:      look.Avatar,
		Banner:      look.Banner,
		Background:  look.Background,
		Blur:        look.BackgroundBlur,
		About:       look.About,
		AccentColor: look.AccentColor,
		AccentFrom:  look.AccentFrom,
		Country:     look.Country,
		Widget: profileWidget{
			Color: look.WidgetColor, Visualizer: look.WidgetVisualizer, Background: look.WidgetBackground,
			Cover: look.WidgetCover, Client: look.WidgetClient,
		},
		Layout: layout,
		Theme:  theme,
		Connections: each(shown, func(row db.APIStatsConnectionsRow) profileConnection {
			return profileConnection{row.Service, row.AccountName, row.AccountUrl}
		}),
		CreatedAt:            user.CreatedAt,
		Plays:                totals.Plays,
		ListeningMs:          totals.ListeningMs,
		UnknownDurationPlays: totals.UnknownDurationPlays,
		Followers:            circle.Followers,
		Following:            circle.Following,
		You:                  you,
		NowPlaying:           seenBy(current, owner),
		LastPlayed:           seenBy(last, owner),
		FirstPlayAt:          look.FirstPlayAt,
	})
}

// seenBy returns what the one user asked about plays, as the user or anyone else may see it.
func seenBy(found []live.User, owner bool) *live.NowPlaying {
	if len(found) == 0 {
		return nil
	}
	return found[0].SeenBy(owner)
}

// streamNowPlaying answers with a stream. The first event says what is playing, and each later one
// what changed.
func streamNowPlaying(r *Request) error {
	user, err := loadVisibleUser(r)
	if err != nil || user == nil {
		return err
	}
	caller, err := r.Identify("Bearer")
	if err != nil {
		return err
	}
	current, err := live.Current(r.Ctx, r.App.Queries(), []int64{user.ID})
	if err != nil {
		return err
	}
	// nginx would hold events back otherwise.
	r.SetHeader("X-Accel-Buffering", "no")
	watcher := live.Viewer{UserID: user.ID, Address: r.ClientIP()}
	if isOwner(*user, caller) {
		watcher.OwnerToken = &caller.TokenID
	}
	joined, err := r.streams.Join(r.App, watcher, seenBy(current, watcher.OwnerToken != nil), r.openEventStream)
	if err != nil || joined {
		return err
	}
	r.SetHeader("Retry-After", "60")
	return r.Fail(CodeRateLimited, "too many open streams, try again later")
}

// openEventStream sends the head of an answer that lasts until its connection closes, and takes the
// connection from the server.
func (r *Request) openEventStream() (*net.TCPConn, error) {
	header := r.gin.Writer.Header()
	conn, _, err := r.gin.Writer.Hijack()
	if err != nil {
		return nil, err
	}
	r.sent = true
	head := "HTTP/1.1 200 \r\nContent-Type: text/event-stream; charset=UTF-8\r\n"
	for _, name := range []string{
		"Access-Control-Allow-Origin", "Access-Control-Expose-Headers",
		"X-RateLimit-Limit", "X-RateLimit-Remaining", "X-RateLimit-Reset-In", "X-Accel-Buffering",
	} {
		for _, value := range header[name] {
			head += name + ": " + value + "\r\n"
		}
	}
	head += "Cache-Control: no-cache\r\nConnection: keep-alive\r\n\r\n"
	_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	if _, err := conn.Write([]byte(head)); err != nil {
		_ = conn.Close()
		return nil, err
	}
	_ = conn.SetWriteDeadline(time.Time{})
	return conn.(*net.TCPConn), nil
}

func statsSummary(r *Request) error {
	user, err := loadVisibleUser(r)
	if err != nil || user == nil {
		return err
	}
	span, err := statsRange(r)
	if err != nil || span == nil {
		return err
	}
	summary, err := stats.Summarize(r.Ctx, r.App.Queries(), user.ID, *span)
	if err != nil {
		return err
	}
	return r.JSON(http.StatusOK, summary)
}

func statsTop(r *Request) error {
	user, err := loadVisibleUser(r)
	if err != nil || user == nil {
		return err
	}
	kind := stats.Kind(r.Param("kind"))
	if !slices.Contains([]stats.Kind{stats.Artists, stats.Albums, stats.Tracks, stats.Genres, stats.Countries, stats.Years}, kind) {
		return r.Fail(CodeNotFound, "no such top list")
	}
	query, err := r.Query()
	if err != nil {
		return err
	}
	limit, ok := intParam(query.Ptr("limit"), 50, 1, 200)
	if !ok {
		return r.Fail(CodeInvalidRequest, "limit is 1 to 200")
	}
	offset, ok := intParam(query.Ptr("offset"), 0, 0, 1_000_000_000)
	if !ok {
		return r.Fail(CodeInvalidRequest, "offset is 0 or more")
	}
	span, err := statsRange(r)
	if err != nil || span == nil {
		return err
	}
	q := r.App.Queries()
	value := query.Ptr("artist")
	if value == nil {
		items, err := stats.Top(r.Ctx, q, user.ID, *span, kind, limit, offset)
		if err != nil {
			return err
		}
		return r.JSON(http.StatusOK, itemsJSON[stats.Item]{items})
	}
	id, ok := intParam(value, 0, 1, math.MaxInt64)
	if !ok || kind != stats.Tracks {
		return r.Fail(CodeInvalidRequest, "artist is an id, for tracks only")
	}
	artist, err := catalog.FollowArtist(r.Ctx, q, id)
	if err != nil {
		return err
	}
	items, err := stats.TopTracks(r.Ctx, q, user.ID, *span, &artist, limit, offset)
	if err != nil {
		return err
	}
	albums, err := albumsOf(r, each(items, func(item stats.Item) int64 { return *item.ID })...)
	if err != nil {
		return err
	}
	return r.JSON(http.StatusOK, itemsJSON[topTrackOfArtist]{each(items, func(item stats.Item) topTrackOfArtist {
		return topTrackOfArtist{item, albums[*item.ID]}
	})})
}

type topTrackOfArtist struct {
	stats.Item
	Album *titledItem `json:"album"`
}

// numberedBucket is a stats.Bucket whose label is a number.
type numberedBucket struct {
	Bucket               int   `json:"bucket"`
	Plays                int64 `json:"plays"`
	ListeningMs          int64 `json:"listening_ms"`
	UnknownDurationPlays int64 `json:"unknown_duration_plays"`
}

func statsActivity(r *Request) error {
	user, err := loadVisibleUser(r)
	if err != nil || user == nil {
		return err
	}
	query, err := r.Query()
	if err != nil {
		return err
	}
	name, _ := query.Get("bucket")
	kind := stats.BucketKind(name)
	if !slices.Contains([]stats.BucketKind{stats.Day, stats.Week, stats.Month, stats.HourOfDay, stats.Weekday}, kind) {
		return r.Fail(CodeInvalidRequest, "bucket is day, week, month, hour_of_day or weekday")
	}
	span, err := statsRange(r)
	if err != nil || span == nil {
		return err
	}
	buckets, err := stats.Activity(r.Ctx, r.App.Queries(), user.ID, *span, kind)
	if err != nil {
		return err
	}
	if !kind.IsNumber() {
		return r.JSON(http.StatusOK, buckets)
	}
	numbered := make([]numberedBucket, len(buckets))
	for i, bucket := range buckets {
		number, err := strconv.Atoi(bucket.Bucket)
		if err != nil {
			return err
		}
		numbered[i] = numberedBucket{number, bucket.Plays, bucket.ListeningMs, bucket.UnknownDurationPlays}
	}
	return r.JSON(http.StatusOK, numbered)
}
