package api

import (
	"fmt"
	"math"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/fmtracker/femme/internal/auth"
	"github.com/fmtracker/femme/internal/db"
	"github.com/fmtracker/femme/internal/live"
)

func (s *Server) followRoutes(router gin.IRoutes) {
	router.PUT("/v1/me/following/:username", s.handle(follow))
	router.DELETE("/v1/me/following/:username", s.handle(unfollow))
	router.GET("/v1/me/following/activity", s.handle(followingActivity))
	router.GET("/v1/users/:username/followers", s.handle(listFollows(followers)))
	router.GET("/v1/users/:username/following", s.handle(listFollows(following)))
}

func follow(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if err != nil || caller == nil {
		return err
	}
	user, err := loadVisibleUser(r)
	if err != nil || user == nil {
		return err
	}
	if user.ID == caller.UserID {
		return r.Fail(CodeInvalidRequest, "you cannot follow yourself")
	}
	values := r.App.Values()
	q := r.App.Queries()
	count, err := auth.Hit(r.Ctx, q, fmt.Sprintf("follow:%d", caller.UserID), 60*60)
	if err != nil {
		return err
	}
	if uint32(count) > values.FollowsPerHour {
		return r.Fail(CodeRateLimited, "too many follows, try again later")
	}
	state, err := q.FollowsState(r.Ctx, db.FollowsStateParams{FollowerID: caller.UserID, FollowedID: user.ID})
	if err != nil {
		return err
	}
	if !state.Known {
		if state.Total >= int64(values.Following) {
			return r.Fail(CodeConflict, "you can follow at most %d people", values.Following)
		}
		if err := q.FollowsAdd(r.Ctx, db.FollowsAddParams{FollowerID: caller.UserID, FollowedID: user.ID}); err != nil {
			return err
		}
	}
	r.Status(http.StatusNoContent)
	return nil
}

// unfollow answers always the same, so it does not tell whether a private user is there.
func unfollow(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if err != nil || caller == nil {
		return err
	}
	if name := r.Param("username"); auth.ValidUsername(name) {
		if err := r.App.Queries().FollowsRemove(r.Ctx, db.FollowsRemoveParams{FollowerID: caller.UserID, Username: name}); err != nil {
			return err
		}
	}
	r.Status(http.StatusNoContent)
	return nil
}

// followSide reads one side of who follows a user.
type followSide func(*Request, db.FollowsFollowersParams) ([]db.FollowsFollowersRow, error)

func followers(r *Request, page db.FollowsFollowersParams) ([]db.FollowsFollowersRow, error) {
	return r.App.Queries().FollowsFollowers(r.Ctx, page)
}

func following(r *Request, page db.FollowsFollowersParams) ([]db.FollowsFollowersRow, error) {
	found, err := r.App.Queries().FollowsFollowing(r.Ctx, db.FollowsFollowingParams(page))
	rows := make([]db.FollowsFollowersRow, len(found))
	for i, row := range found {
		rows[i] = db.FollowsFollowersRow(row)
	}
	return rows, err
}

// listFollows answers latest first. Private users are left out, except the caller.
func listFollows(side followSide) handler {
	return func(r *Request) error {
		user, err := loadVisibleUser(r)
		if err != nil || user == nil {
			return err
		}
		query, err := r.Query()
		if err != nil {
			return err
		}
		limit, ok := intParam(query.Ptr("limit"), 50, 1, 200)
		if !ok {
			return r.Fail(CodeInvalidRequest, "limit is 1 to 200")
		}
		before, ok := intParam(query.Ptr("before"), math.MaxInt64, 1, math.MaxInt64)
		if !ok {
			return r.Fail(CodeInvalidRequest, "invalid cursor")
		}
		caller, err := r.Identify("Bearer")
		if err != nil {
			return err
		}
		// One extra row tells whether another page exists.
		rows, err := side(r, db.FollowsFollowersParams{UserID: user.ID, Viewer: viewer(caller), Before: before, Most: limit + 1})
		if err != nil {
			return err
		}
		var next *int64
		if int64(len(rows)) > limit {
			rows = rows[:limit]
			next = &rows[limit-1].ID
		}
		type item struct {
			Username    string  `json:"username"`
			DisplayName *string `json:"display_name"`
			Avatar      *string `json:"avatar"`
			FollowedAt  int64   `json:"followed_at"`
		}
		items := make([]item, len(rows))
		for i, row := range rows {
			items[i] = item{row.Username, row.DisplayName, row.Avatar, row.FollowedAt}
		}
		return r.JSON(http.StatusOK, struct {
			Items []item `json:"items"`
			Next  *int64 `json:"next"`
		}{items, next})
	}
}

// followingActivity puts whoever plays something now first, then by the last play.
func followingActivity(r *Request) error {
	caller, err := r.Require(auth.AccessPrivate)
	if err != nil || caller == nil {
		return err
	}
	query, err := r.Query()
	if err != nil {
		return err
	}
	limit, ok := intParam(query.Ptr("limit"), 20, 1, 100)
	if !ok {
		return r.Fail(CodeInvalidRequest, "limit is 1 to 100")
	}
	q := r.App.Queries()
	rows, err := q.FollowsActivity(r.Ctx, db.FollowsActivityParams{UserID: caller.UserID, Most: limit})
	if err != nil {
		return err
	}
	ids := make([]int64, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	users, err := live.Current(r.Ctx, q, ids)
	if err != nil {
		return err
	}
	playing := make(map[int64]*live.NowPlaying, len(users))
	for _, one := range users {
		playing[one.UserID] = one.SeenBy(false)
	}

	type play struct {
		Artist     live.Artist  `json:"artist"`
		Track      live.Titled  `json:"track"`
		Album      *live.Titled `json:"album"`
		ListenedAt int64        `json:"listened_at"`
	}
	type item struct {
		Username    string           `json:"username"`
		DisplayName *string          `json:"display_name"`
		Avatar      *string          `json:"avatar"`
		NowPlaying  *live.NowPlaying `json:"now_playing"`
		LastPlay    *play            `json:"last_play"`
	}
	items := make([]item, len(rows))
	for i, row := range rows {
		items[i] = item{Username: row.Username, DisplayName: row.DisplayName, Avatar: row.Avatar, NowPlaying: playing[row.ID]}
		if row.TrackID == nil {
			continue
		}
		last := &play{
			Artist:     live.Artist{ID: *row.ArtistID, Name: *row.Artist},
			Track:      live.Titled{ID: *row.TrackID, Title: *row.Title},
			ListenedAt: *row.ListenedAt,
		}
		if row.AlbumID != nil {
			last.Album = &live.Titled{ID: *row.AlbumID, Title: *row.Album}
		}
		items[i].LastPlay = last
	}
	return r.JSON(http.StatusOK, struct {
		Items []item `json:"items"`
	}{items})
}
