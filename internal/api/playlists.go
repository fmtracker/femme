package api

// Playlists are tracks in an order, kept by one user and whoever joined through an invitation.
//
// A playlist of a private user shows to that user only. One marked private shows to its members too.
// A private user cannot change the playlists of others, who may not know there is one.

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	"github.com/fmtracker/femme/internal/auth"
	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/compat"
	"github.com/fmtracker/femme/internal/corrections"
	"github.com/fmtracker/femme/internal/db"
	"github.com/fmtracker/femme/internal/text"
)

func (s *Server) playlistRoutes(router gin.IRoutes) {
	router.GET("/v1/users/:username/playlists", s.handle(userPlaylists))
	router.GET("/v1/me/playlists", s.handle(myPlaylists))
	router.POST("/v1/me/playlists", s.handle(createPlaylist))
	router.GET("/v1/playlists/:id", s.handle(showPlaylist))
	router.PATCH("/v1/playlists/:id", s.handle(updatePlaylist))
	router.DELETE("/v1/playlists/:id", s.handle(deletePlaylist))
	router.PUT("/v1/playlists/:id/tracks/:track", s.handle(addPlaylistTrack))
	router.PATCH("/v1/playlists/:id/tracks/:track", s.handle(movePlaylistTrack))
	router.DELETE("/v1/playlists/:id/tracks/:track", s.handle(removePlaylistTrack))
	router.POST("/v1/playlists/:id/invite", s.handle(inviteToPlaylist))
	router.DELETE("/v1/playlists/:id/invite", s.handle(closePlaylistInvite))
	router.POST("/v1/playlists/:id/members", s.handle(joinPlaylist))
	router.DELETE("/v1/playlists/:id/members/:username", s.handle(removePlaylistMember))
}

const (
	maxTitle        = 100
	maxDescription  = 1000
	titleRule       = "a title is 1 to 100 characters, without hidden ones"
	descriptionRule = "a description is at most 1000 characters"

	privateMemberRule = "a private profile cannot take part in the playlists of others, who would not see it"
)

type listedPlaylist struct {
	ID          int64   `json:"id"`
	Title       string  `json:"title"`
	Description *string `json:"description"`
	IsPrivate   bool    `json:"is_private"`
	Owner       person  `json:"owner"`
	Tracks      int64   `json:"tracks"`
	// Up to four of its artists, for a picture.
	Artists   []int64 `json:"artists"`
	UpdatedAt int64   `json:"updated_at"`
	// Whether it has the track that was asked about.
	Has *bool `json:"has"`
}

func newListedPlaylist(row db.PlaylistsMineRow) listedPlaylist {
	return listedPlaylist{
		ID:          row.ID,
		Title:       row.Title,
		Description: row.Description,
		IsPrivate:   row.IsPrivate,
		Owner:       person{row.Username, row.DisplayName, row.Avatar},
		Tracks:      row.Tracks,
		Artists:     row.Artists,
		UpdatedAt:   row.UpdatedAt,
	}
}

type playlistList struct {
	Items []listedPlaylist `json:"items"`
}

// userPlaylists answers with their own and those they joined, as far as the caller may see them.
func userPlaylists(r *Request) error {
	user, err := loadVisibleUser(r)
	if err != nil || user == nil {
		return err
	}
	caller, err := r.Identify("Bearer")
	if err != nil {
		return err
	}
	rows, err := r.App.Queries().PlaylistsOfUser(r.Ctx, db.PlaylistsOfUserParams{Viewer: viewer(caller), UserID: user.ID})
	if err != nil {
		return err
	}
	hidden, err := r.conceals(user, "playlists")
	if err != nil {
		return err
	}
	if hidden {
		rows = nil
	}
	items := make([]listedPlaylist, len(rows))
	for i, row := range rows {
		items[i] = newListedPlaylist(db.PlaylistsMineRow(row))
	}
	return r.JSON(http.StatusOK, playlistList{items})
}

// myPlaylists answers with the playlists the caller may change, and with `track` whether each has it.
func myPlaylists(r *Request) error {
	caller, err := r.Require(auth.AccessPrivate)
	if err != nil || caller == nil {
		return err
	}
	query, err := r.Query()
	if err != nil {
		return err
	}
	var track *int64
	if given, ok := query.Get("track"); ok {
		id, ok := compat.ParseInt(given, 64)
		if !ok {
			return r.Fail(CodeInvalidRequest, "track is a number")
		}
		track = &id
	}
	rows, err := r.App.Queries().PlaylistsMine(r.Ctx, db.PlaylistsMineParams{Viewer: &caller.UserID, UserID: caller.UserID, Track: track})
	if err != nil {
		return err
	}
	items := make([]listedPlaylist, len(rows))
	for i, row := range rows {
		items[i] = newListedPlaylist(row)
		if track != nil {
			items[i].Has = &rows[i].Has
		}
	}
	return r.JSON(http.StatusOK, playlistList{items})
}

func createPlaylist(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if err != nil || caller == nil {
		return err
	}
	values := r.App.Values()
	if !values.Playlists {
		return r.TurnedOff("new playlists")
	}
	var body struct {
		Title       string `json:"title"`
		Description string `json:"description" femme:"optional"`
		IsPrivate   bool   `json:"is_private" femme:"optional"`
	}
	if !r.Parse(&body) {
		return r.Fail(CodeInvalidRequest, "expected title, and optionally description and is_private")
	}
	title, ok := text.CleanLine(body.Title, maxTitle)
	if !ok {
		return r.Fail(CodeInvalidRequest, titleRule)
	}
	description, ok := text.CleanBlock(body.Description, maxDescription)
	if !ok {
		return r.Fail(CodeInvalidRequest, descriptionRule)
	}
	id, err := r.App.Queries().PlaylistsCreate(r.Ctx, db.PlaylistsCreateParams{
		OwnerID: caller.UserID, Title: title, Description: description, IsPrivate: body.IsPrivate, Most: int64(values.PlaylistsPerUser),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return r.Fail(CodeConflict, "you can have at most %d playlists", values.PlaylistsPerUser)
	}
	if err != nil {
		return err
	}
	return r.JSON(http.StatusCreated, struct {
		ID int64 `json:"id"`
	}{id})
}

type playlistRole string

const (
	playlistOwner  playlistRole = "owner"
	playlistMember playlistRole = "member"
)

// roleIn returns what the viewer is in the playlist, or nil.
func roleIn(playlist *db.PlaylistsFindRow, viewer *int64) *playlistRole {
	switch {
	case viewer != nil && *viewer == playlist.OwnerID:
		return new(playlistOwner)
	case playlist.Member:
		return new(playlistMember)
	}
	return nil
}

// findPlaylist returns the `:id` of the route as the viewer may see it, or nil. An invitation also
// shows a private playlist.
func findPlaylist(r *Request, q *db.Queries, viewer *int64, key *string) (*db.PlaylistsFindRow, error) {
	id, ok := r.ID("id")
	if !ok {
		return nil, nil
	}
	// Bytes the database would reject are not a key.
	if key != nil {
		if _, ok := auth.ParseSecret(*key); !ok {
			key = nil
		}
	}
	playlist, err := q.PlaylistsFind(r.Ctx, db.PlaylistsFindParams{Viewer: viewer, ID: id, Invite: key})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &playlist, nil
}

func showPlaylist(r *Request) error {
	caller, err := r.Identify("Bearer")
	if err != nil {
		return err
	}
	query, err := r.Query()
	if err != nil {
		return err
	}
	q, viewer := r.App.Queries(), viewer(caller)
	playlist, err := findPlaylist(r, q, viewer, query.Ptr("invite"))
	if err != nil {
		return err
	}
	if playlist == nil {
		return r.Fail(CodeNotFound, "no such playlist")
	}
	memberRows, err := q.PlaylistsMembers(r.Ctx, db.PlaylistsMembersParams{PlaylistID: playlist.ID, Viewer: viewer})
	if err != nil {
		return err
	}
	members := make([]person, len(memberRows))
	for i, row := range memberRows {
		members[i] = person(row)
	}
	rows, err := q.PlaylistsTracks(r.Ctx, db.PlaylistsTracksParams{PlaylistID: playlist.ID, Viewer: viewer})
	if err != nil {
		return err
	}
	type artist struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	}
	type entry struct {
		ID         int64   `json:"id"`
		Title      string  `json:"title"`
		Artist     artist  `json:"artist"`
		DurationMS *int32  `json:"duration_ms"`
		AddedAt    int64   `json:"added_at"`
		AddedBy    *person `json:"added_by"`
	}
	tracks := make([]entry, len(rows))
	for i, row := range rows {
		tracks[i] = entry{ID: row.ID, Title: row.Title, Artist: artist{row.ArtistID, row.Artist}, DurationMS: row.DurationMs, AddedAt: row.AddedAt}
		if row.Username != nil {
			tracks[i].AddedBy = &person{*row.Username, row.DisplayName, row.Avatar}
		}
	}
	role := roleIn(playlist, viewer)
	var invite *string
	if role != nil && *role == playlistOwner {
		invite = playlist.Invite
	}
	return r.JSON(http.StatusOK, struct {
		ID          int64         `json:"id"`
		Title       string        `json:"title"`
		Description *string       `json:"description"`
		IsPrivate   bool          `json:"is_private"`
		Owner       person        `json:"owner"`
		Members     []person      `json:"members"`
		YourRole    *playlistRole `json:"your_role"`
		Invite      *string       `json:"invite"`
		CreatedAt   int64         `json:"created_at"`
		UpdatedAt   int64         `json:"updated_at"`
		Tracks      []entry       `json:"tracks"`
	}{
		ID:          playlist.ID,
		Title:       playlist.Title,
		Description: playlist.Description,
		IsPrivate:   playlist.IsPrivate,
		Owner:       person{playlist.Username, playlist.DisplayName, playlist.Avatar},
		Members:     members,
		YourRole:    role,
		Invite:      invite,
		CreatedAt:   playlist.CreatedAt,
		UpdatedAt:   playlist.UpdatedAt,
		Tracks:      tracks,
	})
}

// holdPlaylist locks the playlist of the route in the caller's transaction, for someone who may
// change it, or everything about it as its owner. Without one, this answers the request and returns
// nil, and the caller rolls back.
func holdPlaylist(r *Request, q *db.Queries, caller *auth.Identity, needed playlistRole) (*db.PlaylistsFindRow, error) {
	id, _ := r.ID("id") // no playlist has the id 0
	if err := q.PlaylistsLock(r.Ctx, id); err != nil {
		return nil, err
	}
	playlist, err := findPlaylist(r, q, &caller.UserID, nil)
	if err != nil {
		return nil, err
	}
	if playlist == nil {
		return nil, r.Fail(CodeNotFound, "no such playlist")
	}
	role := roleIn(playlist, &caller.UserID)
	switch {
	case role == nil:
		return nil, r.Fail(CodeForbidden, "this is somebody else's playlist")
	case *role == playlistOwner:
		return playlist, nil
	case needed == playlistOwner:
		return nil, r.Fail(CodeForbidden, "only the owner may do that")
	}
	isPrivate, err := q.PlaylistsCallerIsPrivate(r.Ctx, caller.UserID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	if err != nil || isPrivate {
		return nil, r.Fail(CodeForbidden, privateMemberRule)
	}
	return playlist, nil
}

// commitPlaylist ends a transaction that changed the playlist.
func commitPlaylist(r *Request, tx pgx.Tx, q *db.Queries, id int64) error {
	if err := q.PlaylistsTouch(r.Ctx, id); err != nil {
		return err
	}
	if err := tx.Commit(r.Ctx); err != nil {
		return err
	}
	r.Status(http.StatusNoContent)
	return nil
}

func updatePlaylist(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if err != nil || caller == nil {
		return err
	}
	var body struct {
		Title       *string `json:"title"`
		Description *string `json:"description"`
		IsPrivate   *bool   `json:"is_private"`
	}
	if !r.Parse(&body) || body.Title == nil && body.Description == nil && body.IsPrivate == nil {
		return r.Fail(CodeInvalidRequest, "expected title, description or is_private")
	}
	if body.Title != nil {
		title, ok := text.CleanLine(*body.Title, maxTitle)
		if !ok {
			return r.Fail(CodeInvalidRequest, titleRule)
		}
		body.Title = &title
	}
	// Empty for none.
	if body.Description != nil {
		description, ok := text.CleanBlock(*body.Description, maxDescription)
		if !ok {
			return r.Fail(CodeInvalidRequest, descriptionRule)
		}
		body.Description = &description
	}
	tx, done, err := r.begin()
	if err != nil {
		return err
	}
	defer done()
	q := db.New(tx)
	playlist, err := holdPlaylist(r, q, caller, playlistOwner)
	if err != nil || playlist == nil {
		return err
	}
	if err := q.PlaylistsUpdate(r.Ctx, db.PlaylistsUpdateParams{ID: playlist.ID, Title: body.Title, IsPrivate: body.IsPrivate, Description: body.Description}); err != nil {
		return err
	}
	return commitPlaylist(r, tx, q, playlist.ID)
}

func deletePlaylist(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if err != nil || caller == nil {
		return err
	}
	tx, done, err := r.begin()
	if err != nil {
		return err
	}
	defer done()
	q := db.New(tx)
	playlist, err := holdPlaylist(r, q, caller, playlistOwner)
	if err != nil || playlist == nil {
		return err
	}
	if err := q.PlaylistsDelete(r.Ctx, playlist.ID); err != nil {
		return err
	}
	if err := tx.Commit(r.Ctx); err != nil {
		return err
	}
	r.Status(http.StatusNoContent)
	return nil
}

func trackParam(r *Request) int64 {
	id, _ := r.ID("track") // no track has the id 0
	return id
}

// addPlaylistTrack adds at the end. One that is there already stays where it is.
func addPlaylistTrack(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if err != nil || caller == nil {
		return err
	}
	track := trackParam(r)
	tx, done, err := r.begin()
	if err != nil {
		return err
	}
	defer done()
	q := db.New(tx)
	// The artist before the playlist, as when artists are joined.
	known, err := corrections.HoldItem(r.Ctx, q, catalog.Tracks, track)
	if err != nil {
		return err
	}
	playlist, err := holdPlaylist(r, q, caller, playlistMember)
	if err != nil || playlist == nil {
		return err
	}
	if !known {
		return r.Fail(CodeNotFound, "no such track")
	}
	state, err := q.PlaylistsTrackState(r.Ctx, db.PlaylistsTrackStateParams{PlaylistID: playlist.ID, TrackID: track})
	if err != nil {
		return err
	}
	if state.Has {
		r.Status(http.StatusNoContent)
		return nil
	}
	if most := r.App.Values().PlaylistTracks; state.Total >= int64(most) {
		return r.Fail(CodeConflict, "a playlist holds at most %d tracks", most)
	}
	if err := q.PlaylistsAddTrack(r.Ctx, db.PlaylistsAddTrackParams{PlaylistID: playlist.ID, TrackID: track, AddedBy: caller.UserID}); err != nil {
		return err
	}
	return commitPlaylist(r, tx, q, playlist.ID)
}

func movePlaylistTrack(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if err != nil || caller == nil {
		return err
	}
	var body struct {
		Position int64 `json:"position"`
	}
	if !r.Parse(&body) {
		return r.Fail(CodeInvalidRequest, "expected position")
	}
	if body.Position < 1 {
		return r.Fail(CodeInvalidRequest, "positions start at 1")
	}
	tx, done, err := r.begin()
	if err != nil {
		return err
	}
	defer done()
	q := db.New(tx)
	playlist, err := holdPlaylist(r, q, caller, playlistMember)
	if err != nil || playlist == nil {
		return err
	}
	track := trackParam(r)
	held, err := q.PlaylistsHoldTrack(r.Ctx, db.PlaylistsHoldTrackParams{PlaylistID: playlist.ID, TrackID: track})
	if err != nil {
		return err
	}
	if held != 1 {
		return r.Fail(CodeNotFound, "that track is not in the playlist")
	}
	// Past the end is the end.
	if err := q.PlaylistsMoveTrack(r.Ctx, db.PlaylistsMoveTrackParams{PlaylistID: playlist.ID, TrackID: track, Position: body.Position}); err != nil {
		return err
	}
	return commitPlaylist(r, tx, q, playlist.ID)
}

func removePlaylistTrack(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if err != nil || caller == nil {
		return err
	}
	tx, done, err := r.begin()
	if err != nil {
		return err
	}
	defer done()
	q := db.New(tx)
	playlist, err := holdPlaylist(r, q, caller, playlistMember)
	if err != nil || playlist == nil {
		return err
	}
	removed, err := q.PlaylistsRemoveTrack(r.Ctx, db.PlaylistsRemoveTrackParams{PlaylistID: playlist.ID, TrackID: trackParam(r)})
	if err != nil {
		return err
	}
	if removed != 1 {
		return r.Fail(CodeNotFound, "that track is not in the playlist")
	}
	return commitPlaylist(r, tx, q, playlist.ID)
}

// inviteToPlaylist makes a new invitation, which ends the one before.
func inviteToPlaylist(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if err != nil || caller == nil {
		return err
	}
	key := auth.NewKey()
	if stored, err := setPlaylistInvite(r, caller, &key); err != nil || !stored {
		return err
	}
	return r.JSON(http.StatusCreated, struct {
		Invite string `json:"invite"`
	}{key})
}

// closePlaylistInvite ends the invitation. Whoever joined stays.
func closePlaylistInvite(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if err != nil || caller == nil {
		return err
	}
	if stored, err := setPlaylistInvite(r, caller, nil); err != nil || !stored {
		return err
	}
	r.Status(http.StatusNoContent)
	return nil
}

func setPlaylistInvite(r *Request, caller *auth.Identity, key *string) (bool, error) {
	tx, done, err := r.begin()
	if err != nil {
		return false, err
	}
	defer done()
	q := db.New(tx)
	playlist, err := holdPlaylist(r, q, caller, playlistOwner)
	if err != nil || playlist == nil {
		return false, err
	}
	if err := q.PlaylistsSetInvite(r.Ctx, db.PlaylistsSetInviteParams{ID: playlist.ID, Invite: key}); err != nil {
		return false, err
	}
	err = tx.Commit(r.Ctx)
	return err == nil, err
}

func joinPlaylist(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if err != nil || caller == nil {
		return err
	}
	var body struct {
		Invite string `json:"invite"`
	}
	if !r.Parse(&body) {
		return r.Fail(CodeInvalidRequest, "expected invite")
	}
	tx, done, err := r.begin()
	if err != nil {
		return err
	}
	defer done()
	q := db.New(tx)
	id, _ := r.ID("id") // no playlist has the id 0
	if err := q.PlaylistsLock(r.Ctx, id); err != nil {
		return err
	}
	playlist, err := findPlaylist(r, q, &caller.UserID, &body.Invite)
	if err != nil {
		return err
	}
	const gone = "this invitation does not work any more"
	if playlist == nil {
		return r.Fail(CodeNotFound, gone)
	}
	if roleIn(playlist, &caller.UserID) != nil {
		r.Status(http.StatusNoContent)
		return nil
	}
	// A public playlist is found without the right key too.
	if playlist.Invite == nil || *playlist.Invite != body.Invite {
		return r.Fail(CodeNotFound, gone)
	}
	state, err := q.PlaylistsJoinState(r.Ctx, db.PlaylistsJoinStateParams{UserID: caller.UserID, PlaylistID: playlist.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return r.Fail(CodeUnauthorized, "account no longer exists")
	}
	if err != nil {
		return err
	}
	if state.IsPrivate {
		return r.Fail(CodeForbidden, privateMemberRule)
	}
	if most := r.App.Values().PlaylistMembers; state.Members >= int64(most) {
		return r.Fail(CodeConflict, "a playlist has at most %d members", most)
	}
	if err := q.PlaylistsJoin(r.Ctx, db.PlaylistsJoinParams{PlaylistID: playlist.ID, UserID: caller.UserID}); err != nil {
		return err
	}
	if err := tx.Commit(r.Ctx); err != nil {
		return err
	}
	r.Status(http.StatusNoContent)
	return nil
}

// removePlaylistMember lets the owner remove anyone, and a member only themselves. What they added
// stays.
func removePlaylistMember(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if err != nil || caller == nil {
		return err
	}
	q := r.App.Queries()
	playlist, err := findPlaylist(r, q, &caller.UserID, nil)
	if err != nil {
		return err
	}
	if playlist == nil {
		return r.Fail(CodeNotFound, "no such playlist")
	}
	var user *db.PlaylistsMemberRow
	if name := r.Param("username"); auth.ValidUsername(name) {
		row, err := q.PlaylistsMember(r.Ctx, db.PlaylistsMemberParams{PlaylistID: playlist.ID, Username: name})
		switch {
		case err == nil:
			user = &row
		case !errors.Is(err, pgx.ErrNoRows):
			return err
		}
	}
	leaves := user != nil && user.ID == caller.UserID
	if !leaves && playlist.OwnerID != caller.UserID {
		return r.Fail(CodeForbidden, "only the owner may do that")
	}
	if user == nil || user.IsPrivate && !leaves {
		return r.Fail(CodeNotFound, "no such member")
	}
	if err := q.PlaylistsRemoveMember(r.Ctx, db.PlaylistsRemoveMemberParams{PlaylistID: playlist.ID, UserID: user.ID}); err != nil {
		return err
	}
	r.Status(http.StatusNoContent)
	return nil
}
