package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	"github.com/fmtracker/femme/internal/auth"
	"github.com/fmtracker/femme/internal/compat"
	"github.com/fmtracker/femme/internal/db"
	"github.com/fmtracker/femme/internal/profiles"
)

func (s *Server) userRoutes(router gin.IRoutes) {
	router.GET("/v1/users", s.handle(searchUsers))
}

// searchUsers finds public users whose name starts with `q`. Text no name can start with finds nobody.
func searchUsers(r *Request) error {
	query, err := r.Query()
	if err != nil {
		return err
	}
	limit, ok := intParam(query.Ptr("limit"), 10, 1, 50)
	if !ok {
		return r.Fail(CodeInvalidRequest, "limit is 1 to 50")
	}
	type user struct {
		Username    string  `json:"username"`
		DisplayName *string `json:"display_name"`
		Avatar      *string `json:"avatar"`
		CreatedAt   int64   `json:"created_at"`
	}
	var answer struct {
		Users []user `json:"users"`
	}
	if q, _ := query.Get("q"); startsName(q) {
		rows, err := r.App.Queries().UsersSearch(r.Ctx, db.UsersSearchParams{Q: q, Most: limit})
		if err != nil {
			return err
		}
		for _, row := range rows {
			answer.Users = append(answer.Users, user(row))
		}
	}
	return r.JSON(http.StatusOK, answer)
}

func startsName(q string) bool {
	if q == "" || len(q) > 32 {
		return false
	}
	for i := range len(q) {
		if !compat.IsAlnum(q[i]) && q[i] != '_' && q[i] != '-' {
			return false
		}
	}
	return true
}

// PublicUser is what the pages of a user need to know about them.
type PublicUser struct {
	ID        int64
	Username  string
	IsPrivate bool
	CreatedAt int64
}

// findVisible returns the user, or nil when there is none or caller may not know there is one: a
// private profile looks like a missing one to everyone but its owner.
func findVisible(ctx context.Context, q *db.Queries, username string, caller *auth.Identity) (*PublicUser, error) {
	if !auth.ValidUsername(username) {
		return nil, nil
	}
	row, err := q.UsersFindVisible(ctx, username)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	user := PublicUser(row)
	if user.IsPrivate && !isOwner(user, caller) {
		return nil, nil
	}
	return &user, nil
}

// isOwner reports whether caller may see this user even when private.
func isOwner(user PublicUser, caller *auth.Identity) bool {
	id := viewer(caller)
	return id != nil && *id == user.ID
}

// conceals reports whether user keeps the block from whoever asks.
func (r *Request) conceals(user *PublicUser, block profiles.Block) (bool, error) {
	caller, err := r.Identify("Bearer")
	if err != nil || isOwner(*user, caller) {
		return false, err
	}
	return hides(r.Ctx, r.App.Queries(), user.ID, block)
}

// hides reports whether only the user sees the block. What it is made of must then not be readable elsewhere.
func hides(ctx context.Context, q *db.Queries, userID int64, block profiles.Block) (bool, error) {
	return q.UsersHides(ctx, db.UsersHidesParams{Block: string(block), ID: userID})
}

// viewer returns whose private data caller may see, if anyone's.
func viewer(caller *auth.Identity) *int64 {
	if caller == nil || caller.Kind == auth.TokenApp && !caller.Scopes.ReadPrivate {
		return nil
	}
	return &caller.UserID
}

// loadVisibleUser returns the `:username` of a `/v1/users/...` route. Without one to show, this has
// already answered 404 and returns nil.
func loadVisibleUser(r *Request) (*PublicUser, error) {
	caller, err := r.Identify("Bearer")
	if err != nil {
		return nil, err
	}
	user, err := findVisible(r.Ctx, r.App.Queries(), r.Param("username"), caller)
	if err != nil || user != nil {
		return user, err
	}
	return nil, r.Fail(CodeNotFound, "no such user")
}
