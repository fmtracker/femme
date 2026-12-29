package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	"github.com/fmtracker/femme/internal/art"
	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/curation"
	"github.com/fmtracker/femme/internal/db"
	"github.com/fmtracker/femme/internal/objects"
	"github.com/fmtracker/femme/internal/redirects"
	"github.com/fmtracker/femme/internal/scrobbles"
	"github.com/fmtracker/femme/internal/text"
)

// Artists, albums and tracks, as owners change them for everyone. See package curation.
func (s *Server) adminMusicRoutes(router gin.IRoutes) {
	router.GET("/v1/admin/artists/:id", s.admins(adminOwner, adminShowArtist))
	router.GET("/v1/admin/albums/:id", s.admins(adminOwner, adminShowAlbum))
	router.GET("/v1/admin/tracks/:id", s.admins(adminOwner, adminShowTrack))
	for _, kind := range []catalog.Kind{catalog.Artists, catalog.Albums, catalog.Tracks} {
		base := "/v1/admin/" + string(kind) + "/:id"
		router.PATCH(base, s.admins(adminOwner, adminEditItem(kind)))
		router.POST(base+"/merge", s.admins(adminOwner, adminMergeItem(kind)))
		if kind != catalog.Albums {
			router.POST(base+"/lookup", s.admins(adminOwner, adminLookUp(kind)))
		}
		if kind != catalog.Tracks {
			router.PUT(base+"/picture", s.admins(adminOwner, adminSetPicture(kind)))
			router.DELETE(base+"/picture", s.admins(adminOwner, adminRemovePicture(kind)))
			router.GET(base+"/picture/sources", s.admins(adminOwner, adminListPictures(kind)))
			router.POST(base+"/picture/sources", s.admins(adminOwner, adminTakePicture(kind)))
		}
	}
	router.POST("/v1/admin/art/refetch", s.admins(adminOwner, adminRefetchArt))
	router.POST("/v1/admin/artists/:id/split", s.admins(adminOwner, adminSplitArtist))
}

// oneOf is what one item of a kind is called.
func oneOf(kind catalog.Kind) string { return strings.TrimSuffix(string(kind), "s") }

// adminItemID is the `:id` of the route, or the artist that id is another name of.
func (r *Request) adminItemID(q *db.Queries, kind catalog.Kind) (int64, error) {
	if kind == catalog.Artists {
		return catalog.FollowArtist(r.Ctx, q, r.adminID())
	}
	return r.adminID(), nil
}

type adminOtherName struct {
	ID   *int64 `json:"id"`
	Name string `json:"name"`
}

func adminTitles(ctx context.Context, q *db.Queries, kind catalog.Kind, id int64) ([]adminOtherName, error) {
	titles, err := q.AdminMusicTitles(ctx, db.AdminMusicTitlesParams{Kind: string(kind), ItemID: id})
	if err != nil {
		return nil, err
	}
	var names []adminOtherName
	for _, title := range titles {
		names = append(names, adminOtherName{Name: title})
	}
	return names, nil
}

type adminArtistRef struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

func adminShowArtist(r *Request, _ admin) error {
	conn, err := r.App.Acquire(r.Ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	q := db.New(conn)
	id, err := r.adminItemID(q, catalog.Artists)
	if err != nil {
		return err
	}
	row, err := q.AdminMusicArtist(r.Ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return r.Fail(CodeNotFound, "no such artist")
	}
	if err != nil {
		return err
	}
	genres, err := curation.GenresOf(r.Ctx, q, catalog.Artists, row.ID)
	if err != nil {
		return err
	}
	others, err := q.AdminMusicArtistNames(r.Ctx, row.ID)
	if err != nil {
		return err
	}
	var names []adminOtherName
	for _, other := range others {
		names = append(names, adminOtherName{ID: &other.ID, Name: other.Name})
	}
	return r.JSON(http.StatusOK, struct {
		ID         int64            `json:"id"`
		Name       string           `json:"name"`
		Mbid       *string          `json:"mbid"`
		Country    *string          `json:"country"`
		Genres     []string         `json:"genres"`
		Fixed      bool             `json:"fixed"`
		State      string           `json:"state"`
		Plays      int64            `json:"plays"`
		HasPicture bool             `json:"has_picture"`
		OtherNames []adminOtherName `json:"other_names"`
	}{row.ID, row.Name, row.Mbid, row.Country, genres, row.State == "fixed", row.State, row.Plays, row.HasPicture, names})
}

func adminShowAlbum(r *Request, _ admin) error {
	conn, err := r.App.Acquire(r.Ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	q := db.New(conn)
	row, err := q.AdminMusicAlbum(r.Ctx, r.adminID())
	if errors.Is(err, pgx.ErrNoRows) {
		return r.Fail(CodeNotFound, "no such album")
	}
	if err != nil {
		return err
	}
	names, err := adminTitles(r.Ctx, q, catalog.Albums, row.ID)
	if err != nil {
		return err
	}
	return r.JSON(http.StatusOK, struct {
		ID          int64            `json:"id"`
		Title       string           `json:"title"`
		Artist      adminArtistRef   `json:"artist"`
		Mbid        *string          `json:"mbid"`
		ReleaseYear *int16           `json:"release_year"`
		Fixed       bool             `json:"fixed"`
		Plays       int64            `json:"plays"`
		HasPicture  bool             `json:"has_picture"`
		OtherNames  []adminOtherName `json:"other_names"`
	}{row.ID, row.Title, adminArtistRef{row.ArtistID, row.Artist}, row.Mbid, row.ReleaseYear, row.Fixed, row.Plays, row.HasPicture, names})
}

type adminAlbumRef struct {
	ID    int64  `json:"id"`
	Title string `json:"title"`
}

func adminShowTrack(r *Request, _ admin) error {
	conn, err := r.App.Acquire(r.Ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	q := db.New(conn)
	row, err := q.AdminMusicTrack(r.Ctx, r.adminID())
	if errors.Is(err, pgx.ErrNoRows) {
		return r.Fail(CodeNotFound, "no such track")
	}
	if err != nil {
		return err
	}
	genres, err := curation.GenresOf(r.Ctx, q, catalog.Tracks, row.ID)
	if err != nil {
		return err
	}
	names, err := adminTitles(r.Ctx, q, catalog.Tracks, row.ID)
	if err != nil {
		return err
	}
	rows, err := q.AdminMusicTrackAlbums(r.Ctx, row.ID)
	if err != nil {
		return err
	}
	albums := make([]adminAlbumRef, len(rows))
	for i, album := range rows {
		albums[i] = adminAlbumRef(album)
	}
	return r.JSON(http.StatusOK, struct {
		ID          int64            `json:"id"`
		Title       string           `json:"title"`
		Artist      adminArtistRef   `json:"artist"`
		Mbid        *string          `json:"mbid"`
		ReleaseYear *int16           `json:"release_year"`
		DurationMs  *int32           `json:"duration_ms"`
		Genres      []string         `json:"genres"`
		Fixed       bool             `json:"fixed"`
		State       string           `json:"state"`
		Plays       int64            `json:"plays"`
		Albums      []adminAlbumRef  `json:"albums"`
		OtherNames  []adminOtherName `json:"other_names"`
	}{row.ID, row.Title, adminArtistRef{row.ArtistID, row.Artist}, row.Mbid, row.ReleaseYear, row.DurationMs, genres, row.State == "fixed", row.State, row.Plays, albums, names})
}

// answerOutcome says why something was not done, or which item has it all now.
func (r *Request) answerOutcome(kind catalog.Kind, id int64, outcome curation.Outcome) error {
	switch outcome {
	case curation.OutcomeMissing:
		return r.Fail(CodeNotFound, "no such %s", oneOf(kind))
	case curation.OutcomeTaken:
		return r.Fail(CodeConflict, "there is one with that name already, merge them instead")
	case curation.OutcomeOtherArtist:
		return r.Fail(CodeConflict, "they are by different artists, merge those first")
	case curation.OutcomeSame:
		return r.Fail(CodeConflict, "that is the same one")
	}
	return r.JSON(http.StatusOK, struct {
		ID int64 `json:"id"`
	}{id})
}

type itemChanges struct {
	Name        *string   `json:"name"`
	Title       *string   `json:"title"`
	Country     *string   `json:"country"`
	Mbid        *string   `json:"mbid"`
	ReleaseYear *int32    `json:"release_year"`
	DurationMs  *int32    `json:"duration_ms"`
	Genres      *[]string `json:"genres"`
}

// check returns the changes that items of the kind can have, or why one is not allowed.
func (body itemChanges) check(kind catalog.Kind) (changes curation.Changes, refused string) {
	changes.Mbid = body.Mbid
	name := body.Title
	if kind == catalog.Artists {
		name = body.Name
	}
	if name != nil {
		clean, ok := text.Clean(*name)
		if !ok {
			return changes, "names are 1 to 800 bytes of text"
		}
		changes.Name = &clean
	}
	if body.Mbid != nil && *body.Mbid != "" && scrobbles.ValidMbid(body.Mbid) == nil {
		return changes, "mbid is an id of MusicBrainz"
	}
	if kind == catalog.Artists && body.Country != nil {
		// Also codes that only MusicBrainz has, such as XW.
		if code := *body.Country; code != "" && (len(code) != 2 || !isUpper(code[0]) || !isUpper(code[1])) {
			return changes, "a country is a code of two capital letters, such as SE"
		}
		changes.Country = body.Country
	}
	if kind != catalog.Artists && body.ReleaseYear != nil {
		if year := *body.ReleaseYear; year != 0 && (year < 1000 || year > 2100) {
			return changes, "release_year is 1000 to 2100"
		}
		changes.ReleaseYear = body.ReleaseYear
	}
	if kind == catalog.Tracks && body.DurationMs != nil {
		if length := int64(*body.DurationMs); length != 0 && scrobbles.ValidDuration(&length) == nil {
			return changes, "duration_ms is at most a day"
		}
		changes.DurationMs = body.DurationMs
	}
	if kind != catalog.Albums && body.Genres != nil {
		if len(*body.Genres) > curation.MaxGenres {
			return changes, "at most 10 genres"
		}
		genres := make([]string, len(*body.Genres))
		for i, genre := range *body.Genres {
			clean, ok := text.Clean(genre)
			if !ok || len(clean) > 100 {
				return changes, "a genre is 1 to 100 bytes of text"
			}
			genres[i] = clean
		}
		changes.Genres = &genres
	}
	return changes, ""
}

func isUpper(c byte) bool { return c >= 'A' && c <= 'Z' }

// changedFields names what the changes set.
func changedFields(changes curation.Changes) []string {
	var fields []string
	for _, field := range []struct {
		name string
		set  bool
	}{
		{"name", changes.Name != nil}, {"country", changes.Country != nil}, {"mbid", changes.Mbid != nil},
		{"release_year", changes.ReleaseYear != nil}, {"duration_ms", changes.DurationMs != nil}, {"genres", changes.Genres != nil},
	} {
		if field.set {
			fields = append(fields, field.name)
		}
	}
	return fields
}

// nameOf is the name of an item, or "it" when there is no such item.
func nameOf(ctx context.Context, q *db.Queries, kind catalog.Kind, id int64) (name string, err error) {
	switch kind {
	case catalog.Artists:
		name, err = q.AdminMusicArtistName(ctx, id)
	case catalog.Albums:
		name, err = q.AdminMusicAlbumTitle(ctx, id)
	case catalog.Tracks:
		name, err = q.AdminMusicTrackTitle(ctx, id)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return "it", nil
	}
	return name, err
}

func adminEditItem(kind catalog.Kind) func(*Request, admin) error {
	return func(r *Request, a admin) error {
		var body itemChanges
		if !r.Parse(&body) {
			return r.Fail(CodeInvalidRequest, "expected the fields to change")
		}
		changes, refused := body.check(kind)
		if refused != "" {
			return r.Fail(CodeInvalidRequest, "%s", refused)
		}
		fields := changedFields(changes)
		if len(fields) == 0 {
			return r.Fail(CodeInvalidRequest, "expected the fields to change")
		}

		conn, err := r.App.Acquire(r.Ctx)
		if err != nil {
			return err
		}
		defer conn.Release()
		q := db.New(conn)
		id, err := r.adminItemID(q, kind)
		if err != nil {
			return err
		}
		before, err := nameOf(r.Ctx, q, kind, id)
		if err != nil {
			return err
		}
		var now int64
		var outcome curation.Outcome
		if kind == catalog.Artists {
			now, outcome, err = curation.EditArtist(r.Ctx, conn, id, changes)
		} else {
			now, outcome, err = curation.EditTitle(r.Ctx, conn, kind, id, changes)
		}
		if err != nil {
			return err
		}
		if err := r.answerOutcome(kind, now, outcome); err != nil || outcome != curation.OutcomeDone {
			return err
		}
		detail := strings.Join(fields, ", ")
		if changes.Name != nil {
			detail = before + " is now " + *changes.Name
		}
		return a.record(r.Ctx, q, oneOf(kind)+".edit", strconv.FormatInt(now, 10), &detail)
	}
}

func adminMergeItem(kind catalog.Kind) func(*Request, admin) error {
	return func(r *Request, a admin) error {
		var body struct {
			Into int64 `json:"into"`
		}
		if !r.Parse(&body) {
			return r.Fail(CodeInvalidRequest, "expected into, an id")
		}
		conn, err := r.App.Acquire(r.Ctx)
		if err != nil {
			return err
		}
		defer conn.Release()
		id := r.adminID()
		var now int64
		var outcome curation.Outcome
		if kind == catalog.Artists {
			now, outcome, err = curation.MergeArtist(r.Ctx, conn, id, body.Into)
		} else {
			now, outcome, err = curation.MergeTitle(r.Ctx, conn, kind, id, body.Into)
		}
		if err != nil {
			return err
		}
		if err := r.answerOutcome(kind, now, outcome); err != nil || outcome != curation.OutcomeDone {
			return err
		}
		return a.record(r.Ctx, db.New(conn), oneOf(kind)+".merge", strconv.FormatInt(id, 10), new(strconv.FormatInt(now, 10)))
	}
}

func adminSplitArtist(r *Request, a admin) error {
	conn, err := r.App.Acquire(r.Ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	id := r.adminID()
	split, err := redirects.Split(r.Ctx, conn, id)
	if err != nil {
		return err
	}
	if !split {
		return r.Fail(CodeNotFound, "this is not another name of an artist")
	}
	if err := a.record(r.Ctx, db.New(conn), "artist.split", strconv.FormatInt(id, 10), nil); err != nil {
		return err
	}
	r.Status(http.StatusNoContent)
	return nil
}

func adminLookUp(kind catalog.Kind) func(*Request, admin) error {
	return func(r *Request, a admin) error {
		conn, err := r.App.Acquire(r.Ctx)
		if err != nil {
			return err
		}
		defer conn.Release()
		q := db.New(conn)
		id := r.adminID()
		found, err := curation.LookUp(r.Ctx, q, kind, id)
		if err != nil {
			return err
		}
		if !found {
			return r.Fail(CodeNotFound, "no such %s", oneOf(kind))
		}
		if err := a.record(r.Ctx, q, oneOf(kind)+".lookup", strconv.FormatInt(id, 10), nil); err != nil {
			return err
		}
		r.Status(http.StatusNoContent)
		return nil
	}
}

const maxPicture = 1024 * 1024

// adminSetPicture takes a body that is the image itself.
func adminSetPicture(kind catalog.Kind) func(*Request, admin) error {
	return func(r *Request, a admin) error {
		image := r.Body()
		if len(image) > maxPicture {
			return r.Fail(CodeInvalidRequest, "a picture is at most 1 MB")
		}
		if objects.CoverType(image) == "" {
			return r.Fail(CodeInvalidRequest, "send a JPEG, PNG or WebP image")
		}
		return r.storePicture(a, kind, image)
	}
}

func (r *Request) storePicture(a admin, kind catalog.Kind, image []byte) error {
	conn, err := r.App.Acquire(r.Ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	q := db.New(conn)
	id, err := r.adminItemID(q, kind)
	if err != nil {
		return err
	}
	// shortcut: always in the database, as admins set few; move to the bucket like package covers when they grow to gigabytes.
	var stored int64
	if kind == catalog.Artists {
		stored, err = q.AdminMusicSetArtistPicture(r.Ctx, db.AdminMusicSetArtistPictureParams{ID: id, Image: image})
	} else {
		stored, err = q.AdminMusicSetAlbumPicture(r.Ctx, db.AdminMusicSetAlbumPictureParams{ID: id, Image: image})
	}
	if err != nil {
		return err
	}
	if stored != 1 {
		return r.Fail(CodeNotFound, "no such %s", oneOf(kind))
	}
	if err := a.record(r.Ctx, q, oneOf(kind)+".picture", strconv.FormatInt(id, 10), new("set")); err != nil {
		return err
	}
	r.Status(http.StatusNoContent)
	return nil
}

// picturesFromEach asks the sources for the picture of the item, or only one of them. It fails with
// pgx.ErrNoRows when there is no such item.
func (r *Request) picturesFromEach(kind catalog.Kind, size art.Size, only string) ([]*art.Image, error) {
	if kind == catalog.Artists {
		artist, err := r.App.Queries().ArtArtist(r.Ctx, r.adminID())
		if err != nil {
			return nil, err
		}
		return r.finder.ArtistFromEach(r.Ctx, artist, size, only), nil
	}
	album, err := r.App.Queries().ArtAlbum(r.Ctx, r.adminID())
	if err != nil {
		return nil, err
	}
	return r.finder.AlbumFromEach(r.Ctx, album, size, only), nil
}

type adminPicture struct {
	Source string `json:"source"`
	Type   string `json:"type"`
	Image  []byte `json:"image"`
}

// adminListPictures shows what each source has now, so that an owner can take the right one.
func adminListPictures(kind catalog.Kind) func(*Request, admin) error {
	return func(r *Request, _ admin) error {
		images, err := r.picturesFromEach(kind, art.Medium, "")
		if errors.Is(err, pgx.ErrNoRows) {
			return r.Fail(CodeNotFound, "no such %s", oneOf(kind))
		}
		if err != nil {
			return err
		}
		items := make([]adminPicture, len(images))
		for i, image := range images {
			items[i] = adminPicture{image.Source, image.ContentType, image.Body}
		}
		return r.JSON(http.StatusOK, struct {
			Items []adminPicture `json:"items"`
		}{items})
	}
}

// adminTakePicture sets the picture that a source has.
func adminTakePicture(kind catalog.Kind) func(*Request, admin) error {
	return func(r *Request, a admin) error {
		var body struct {
			Source string `json:"source"`
		}
		if !r.Parse(&body) || body.Source == "" {
			return r.Fail(CodeInvalidRequest, "expected source, the name of one")
		}
		// The large one can be over the limit, mostly at the Cover Art Archive.
		for _, size := range []art.Size{art.Large, art.Medium} {
			images, err := r.picturesFromEach(kind, size, body.Source)
			if errors.Is(err, pgx.ErrNoRows) {
				return r.Fail(CodeNotFound, "no such %s", oneOf(kind))
			}
			if err != nil {
				return err
			}
			if len(images) > 0 && len(images[0].Body) <= maxPicture {
				return r.storePicture(a, kind, images[0].Body)
			}
		}
		return r.Fail(CodeNotFound, "that source has no picture right now")
	}
}

// adminRefetchArt makes all images be asked for again, each when it is next shown. Those that were set stay.
func adminRefetchArt(r *Request, a admin) error {
	r.finder.Forget()
	if err := a.record(r.Ctx, r.App.Queries(), "art.refetch", "all covers", nil); err != nil {
		return err
	}
	r.Status(http.StatusNoContent)
	return nil
}

func adminRemovePicture(kind catalog.Kind) func(*Request, admin) error {
	return func(r *Request, a admin) error {
		conn, err := r.App.Acquire(r.Ctx)
		if err != nil {
			return err
		}
		defer conn.Release()
		q := db.New(conn)
		id, err := r.adminItemID(q, kind)
		if err != nil {
			return err
		}
		removed, err := q.AdminMusicRemovePicture(r.Ctx, db.AdminMusicRemovePictureParams{Kind: string(kind), ItemID: id})
		if err != nil {
			return err
		}
		if removed == 1 {
			if err := a.record(r.Ctx, q, oneOf(kind)+".picture", strconv.FormatInt(id, 10), new("removed")); err != nil {
				return err
			}
		}
		r.Status(http.StatusNoContent)
		return nil
	}
}
