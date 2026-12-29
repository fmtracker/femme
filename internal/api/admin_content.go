package api

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	"github.com/fmtracker/femme/internal/db"
	"github.com/fmtracker/femme/internal/text"
)

// What people wrote or made for others to see: shouts, public playlists and apps.
func (s *Server) adminContentRoutes(router gin.IRoutes) {
	router.GET("/v1/admin/shouts", s.admins(adminModerator, adminListShouts))
	router.DELETE("/v1/admin/shouts/:id", s.admins(adminModerator, adminDeleteShout))
	router.GET("/v1/admin/playlists", s.admins(adminModerator, adminListPlaylists))
	router.PATCH("/v1/admin/playlists/:id", s.admins(adminModerator, adminEditPlaylist))
	router.DELETE("/v1/admin/playlists/:id", s.admins(adminModerator, adminDeletePlaylist))
	router.GET("/v1/admin/apps", s.admins(adminModerator, adminListApps))
	router.DELETE("/v1/admin/apps/:id", s.admins(adminModerator, adminDeleteApp))
}

type adminPerson struct {
	Username    string  `json:"username"`
	DisplayName *string `json:"display_name"`
	Avatar      *string `json:"avatar"`
}

func adminListShouts(r *Request, _ admin) error {
	type item struct {
		ID        int64       `json:"id"`
		Author    adminPerson `json:"author"`
		Profile   adminPerson `json:"profile"`
		Body      string      `json:"body"`
		Item      *shoutItem  `json:"item"`
		CreatedAt int64       `json:"created_at"`
	}
	page, err := r.adminPage()
	if page == nil {
		return err
	}
	rows, err := r.App.Queries().AdminContentShouts(r.Ctx, db.AdminContentShoutsParams{Before: page.before, Q: page.q, Most: page.limit + 1})
	if err != nil {
		return err
	}
	return sendPage(r, page, rows, func(row db.AdminContentShoutsRow) (int64, item) {
		return row.ID, item{
			ID:        row.ID,
			Author:    adminPerson{row.AUsername, row.AName, row.AAvatar},
			Profile:   adminPerson{row.PUsername, row.PName, row.PAvatar},
			Body:      row.Body,
			Item:      newShoutItem(row.AlbumID, row.TrackID, row.ItemTitle, row.ItemArtistID, row.ItemArtist),
			CreatedAt: row.CreatedAt,
		}
	})
}

// removeContent runs remove, which deletes something by its id and returns whom or what it was and
// what to remember of it.
func removeContent(r *Request, a admin, action, missing string, remove func(*db.Queries, int64) (target, detail string, err error)) error {
	conn, err := r.App.Acquire(r.Ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	tx, err := conn.Begin(r.Ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(r.Ctx) }()
	q := db.New(tx)
	target, detail, err := remove(q, r.adminID())
	if errors.Is(err, pgx.ErrNoRows) {
		return r.Fail(CodeNotFound, "%s", missing)
	}
	if err != nil {
		return err
	}
	if err := a.record(r.Ctx, q, action, target, &detail); err != nil {
		return err
	}
	if err := tx.Commit(r.Ctx); err != nil {
		return err
	}
	r.Status(http.StatusNoContent)
	return nil
}

func adminDeleteShout(r *Request, a admin) error {
	return removeContent(r, a, "shout.delete", "no such shout", func(q *db.Queries, id int64) (string, string, error) {
		gone, err := q.AdminContentDeleteShout(r.Ctx, id)
		return gone.Target, gone.Detail, err
	})
}

func adminListPlaylists(r *Request, _ admin) error {
	type item struct {
		ID          int64       `json:"id"`
		Title       string      `json:"title"`
		Description *string     `json:"description"`
		Owner       adminPerson `json:"owner"`
		Tracks      int64       `json:"tracks"`
		CreatedAt   int64       `json:"created_at"`
	}
	page, err := r.adminPage()
	if page == nil {
		return err
	}
	rows, err := r.App.Queries().AdminContentPlaylists(r.Ctx, db.AdminContentPlaylistsParams{Before: page.before, Q: page.q, Most: page.limit + 1})
	if err != nil {
		return err
	}
	return sendPage(r, page, rows, func(row db.AdminContentPlaylistsRow) (int64, item) {
		return row.ID, item{
			ID:          row.ID,
			Title:       row.Title,
			Description: row.Description,
			Owner:       adminPerson{row.Username, row.DisplayName, row.Avatar},
			Tracks:      row.Tracks,
			CreatedAt:   row.CreatedAt,
		}
	})
}

func adminEditPlaylist(r *Request, a admin) error {
	var body struct {
		Title       *string `json:"title"`
		Description *string `json:"description"`
	}
	if !r.Parse(&body) || body.Title == nil && body.Description == nil {
		return r.Fail(CodeInvalidRequest, "expected title or description")
	}
	if body.Title != nil {
		title, ok := text.CleanLine(*body.Title, maxTitle)
		if !ok {
			return r.Fail(CodeInvalidRequest, titleRule)
		}
		body.Title = &title
	}
	if body.Description != nil {
		description, ok := text.CleanBlock(*body.Description, maxDescription)
		if !ok {
			return r.Fail(CodeInvalidRequest, descriptionRule)
		}
		body.Description = &description
	}
	conn, err := r.App.Acquire(r.Ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	q := db.New(conn)
	id := r.adminID()
	edited, err := q.AdminContentEditPlaylist(r.Ctx, db.AdminContentEditPlaylistParams{ID: id, Title: body.Title, Description: body.Description})
	if err != nil {
		return err
	}
	if edited != 1 {
		return r.Fail(CodeNotFound, "no such playlist")
	}
	if err := a.record(r.Ctx, q, "playlist.edit", strconv.FormatInt(id, 10), body.Title); err != nil {
		return err
	}
	r.Status(http.StatusNoContent)
	return nil
}

func adminDeletePlaylist(r *Request, a admin) error {
	return removeContent(r, a, "playlist.delete", "no such playlist", func(q *db.Queries, id int64) (string, string, error) {
		gone, err := q.AdminContentDeletePlaylist(r.Ctx, id)
		return gone.Target, gone.Detail, err
	})
}

func adminListApps(r *Request, _ admin) error {
	type item struct {
		ID        int64       `json:"id"`
		Name      string      `json:"name"`
		Owner     adminPerson `json:"owner"`
		Users     int64       `json:"users"`
		CreatedAt int64       `json:"created_at"`
	}
	page, err := r.adminPage()
	if page == nil {
		return err
	}
	rows, err := r.App.Queries().AdminContentApps(r.Ctx, db.AdminContentAppsParams{Before: page.before, Q: page.q, Most: page.limit + 1})
	if err != nil {
		return err
	}
	return sendPage(r, page, rows, func(row db.AdminContentAppsRow) (int64, item) {
		return row.ID, item{
			ID:        row.ID,
			Name:      row.Name,
			Owner:     adminPerson{row.Username, row.DisplayName, row.Avatar},
			Users:     row.Users,
			CreatedAt: row.CreatedAt,
		}
	})
}

// adminDeleteApp also ends what it could do for everyone who let it in.
func adminDeleteApp(r *Request, a admin) error {
	return removeContent(r, a, "app.delete", "no such app", func(q *db.Queries, id int64) (string, string, error) {
		gone, err := q.AdminContentDeleteApp(r.Ctx, id)
		return gone.Target, gone.Detail, err
	})
}
