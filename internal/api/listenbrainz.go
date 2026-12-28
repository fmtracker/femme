package api

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/fmtracker/femme/internal/auth"
	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/imports"
	"github.com/fmtracker/femme/internal/scrobbles"
)

// The ListenBrainz submission protocol, `/1`.

// webScrobblerPath is for players that take the whole address to send plays to, such as Web
// Scrobbler.
const webScrobblerPath = "/webscrobbler"

func (s *Server) listenBrainzRoutes(router gin.IRoutes) {
	for _, path := range []string{"/1/submit-listens", webScrobblerPath} {
		router.POST(path, s.handle(submitListens))
		router.OPTIONS(path, s.handle(listensPreflight))
	}
	router.GET("/1/validate-token", s.handle(validateToken))
	router.POST("/1/playing-now/delete", s.handle(deletePlayingNow))
}

func (r *Request) failListenBrainz(status int, message string) error {
	return r.JSON(status, struct {
		Code  int    `json:"code"`
		Error string `json:"error"`
	}{status, message})
}

type listenStatus struct {
	Status string `json:"status"`
}

// allowAnyOrigin lets a browser extension call from its own origin. A caller is known by the token
// it sends and never by a cookie, so any origin may.
func (r *Request) allowAnyOrigin() {
	const name = "Access-Control-Allow-Origin"
	if !r.HasHeader(name) {
		r.SetHeader(name, "*")
	}
}

func listensPreflight(r *Request) error {
	r.allowAnyOrigin()
	r.SetHeader("Access-Control-Allow-Methods", "POST")
	r.SetHeader("Access-Control-Allow-Headers", "Authorization, Content-Type")
	r.SetHeader("Access-Control-Max-Age", "86400")
	r.Status(http.StatusNoContent)
	return nil
}

// submitter is the caller, if its token may submit plays.
func (r *Request) submitter() (*auth.Identity, error) {
	caller, err := r.Identify("Token")
	if err != nil || caller == nil || !caller.Allows(auth.AccessScrobble) {
		return nil, err
	}
	return caller, nil
}

type listen struct {
	ListenedAt    *int64 `json:"listened_at"`
	TrackMetadata struct {
		ArtistName     string                    `json:"artist_name"`
		TrackName      string                    `json:"track_name"`
		ReleaseName    *string                   `json:"release_name"`
		AdditionalInfo imports.Loose[listenInfo] `json:"additional_info" femme:"optional"`
	} `json:"track_metadata"`
}

// listenInfo is anything a player likes to add. A web page's length of a track can have a fraction,
// and none of this is worth losing a play over.
type listenInfo struct {
	RecordingMbid     imports.Loose[string] `json:"recording_mbid" femme:"optional"`
	ReleaseArtistName imports.Loose[string] `json:"release_artist_name" femme:"optional"`
	DurationMs        imports.Loose[int64]  `json:"duration_ms" femme:"optional"`
	Duration          imports.Loose[int64]  `json:"duration" femme:"optional"`
	DurationPlayedMs  imports.Loose[int64]  `json:"duration_played_ms" femme:"optional"`
	DurationPlayed    imports.Loose[int64]  `json:"duration_played" femme:"optional"`
	SubmissionClient  imports.Loose[string] `json:"submission_client" femme:"optional"`
}

func (l *listen) submission(listenedAt int64) catalog.Submission {
	metadata := &l.TrackMetadata
	info := metadata.AdditionalInfo.Value
	if info == nil {
		info = &listenInfo{}
	}
	return catalog.Submission{
		Artist:        metadata.ArtistName,
		Title:         metadata.TrackName,
		Album:         metadata.ReleaseName,
		AlbumArtist:   info.ReleaseArtistName.Value,
		RecordingMbid: info.RecordingMbid.Value,
		ListenedAt:    listenedAt,
		DurationMs:    scrobbles.ValidDuration(either(info.DurationMs.Value, info.Duration.Value)),
		PlayedMs:      scrobbles.ValidDuration(either(info.DurationPlayedMs.Value, info.DurationPlayed.Value)),
		Client:        info.SubmissionClient.Value,
		Rule:          catalog.RuleClient,
	}
}

func either(ms, seconds *int64) *int64 {
	if ms != nil {
		return ms
	}
	return milliseconds(seconds)
}

// milliseconds is nil when they do not fit.
func milliseconds(seconds *int64) *int64 {
	if seconds == nil {
		return nil
	}
	ms := *seconds * 1000
	if ms/1000 != *seconds {
		return nil
	}
	return &ms
}

type listenType string

func (listenType) Names() []string { return []string{"single", "playing_now", "import"} }

func submitListens(r *Request) error {
	r.allowAnyOrigin()
	caller, err := r.submitter()
	if err != nil {
		return err
	}
	if caller == nil {
		return r.failListenBrainz(http.StatusUnauthorized, "invalid authorization token")
	}
	var document struct {
		ListenType listenType `json:"listen_type"`
		Payload    []listen   `json:"payload"`
	}
	if !r.Parse(&document) {
		return r.failListenBrainz(http.StatusBadRequest, "invalid JSON document")
	}
	most := 1
	if document.ListenType == "import" {
		most = 1000
	}
	if count := len(document.Payload); count == 0 || count > most {
		return r.failListenBrainz(http.StatusBadRequest, "single and playing_now take one listen, import 1 to 1000")
	}

	if document.ListenType == "playing_now" {
		playing := &document.Payload[0]
		if playing.ListenedAt != nil {
			return r.failListenBrainz(http.StatusBadRequest, "playing_now takes no listened_at")
		}
		err := scrobbles.SetNowPlaying(r.Ctx, r.App, caller.UserID, playing.submission(0))
		if errors.Is(err, scrobbles.ErrBadArtist) || errors.Is(err, scrobbles.ErrBadTrack) {
			return r.failListenBrainz(http.StatusBadRequest, "invalid artist_name or track_name")
		}
		if err != nil {
			return err
		}
		return r.JSON(http.StatusOK, listenStatus{"ok"})
	}

	items := make([]catalog.Submission, len(document.Payload))
	for i := range document.Payload {
		played := &document.Payload[i]
		if played.ListenedAt == nil {
			return r.failListenBrainz(http.StatusBadRequest, "listened_at is required")
		}
		items[i] = played.submission(*played.ListenedAt)
		if reason := scrobbles.Rejection(items[i]); reason != "" {
			return r.failListenBrainz(http.StatusBadRequest, string(reason))
		}
	}
	if _, err := scrobbles.Submit(r.Ctx, r.App, caller.UserID, scrobbles.SourceListenbrainz, items); err != nil {
		return err
	}
	return r.JSON(http.StatusOK, listenStatus{"ok"})
}

func validateToken(r *Request) error {
	if r.Header("Authorization") == nil {
		return r.failListenBrainz(http.StatusBadRequest, "you need to provide an Authorization token")
	}
	caller, err := r.submitter()
	if err != nil {
		return err
	}
	answer := struct {
		Code     int     `json:"code"`
		Message  string  `json:"message"`
		Valid    bool    `json:"valid"`
		UserName *string `json:"user_name,omitzero"`
	}{Code: http.StatusOK, Message: "Token invalid."}
	if caller != nil {
		answer.Message, answer.Valid, answer.UserName = "Token valid.", true, &caller.Username
	}
	return r.JSON(http.StatusOK, answer)
}

func deletePlayingNow(r *Request) error {
	caller, err := r.submitter()
	if err != nil {
		return err
	}
	if caller == nil {
		return r.failListenBrainz(http.StatusUnauthorized, "invalid authorization token")
	}
	if err := scrobbles.ClearNowPlaying(r.Ctx, r.App, caller.UserID); err != nil {
		return err
	}
	return r.JSON(http.StatusOK, listenStatus{"ok"})
}
