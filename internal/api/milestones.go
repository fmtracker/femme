package api

import (
	"errors"
	"net/http"
	"slices"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	"github.com/fmtracker/femme/internal/db"
)

func (s *Server) milestoneRoutes(router gin.IRoutes) {
	router.GET("/v1/users/:username/milestones", s.handle(listMilestones))
}

// milestoneSteps are the first milestones. After them there is one every milestoneEvery plays.
var milestoneSteps = []int64{1, 100, 500, 1000, 2500, 5000, 10_000, 25_000}

const milestoneEvery = 50_000

// nextMilestone returns the first milestone after that many plays.
func nextMilestone(plays int64) int64 {
	for _, step := range milestoneSteps {
		if step > plays {
			return step
		}
	}
	return (plays/milestoneEvery + 1) * milestoneEvery
}

// listMilestones answers latest first.
func listMilestones(r *Request) error {
	user, err := loadVisibleUser(r)
	if err != nil || user == nil {
		return err
	}
	type titled struct {
		ID    int64  `json:"id"`
		Title string `json:"title"`
	}
	type milestone struct {
		Plays      int64     `json:"plays"`
		ListenedAt int64     `json:"listened_at"`
		Artist     namedItem `json:"artist"`
		Track      titled    `json:"track"`
		Album      *titled   `json:"album"`
	}
	answer := struct {
		Items []milestone `json:"items"`
		Next  int64       `json:"next"`
	}{Items: []milestone{}, Next: nextMilestone(0)}
	q := r.App.Queries()
	// Each is counted from the one before it.
	next := db.MilestonesNextParams{UserID: user.ID, More: answer.Next - 1}
	for {
		row, err := q.MilestonesNext(r.Ctx, next)
		if errors.Is(err, pgx.ErrNoRows) {
			break
		}
		if err != nil {
			return err
		}
		item := milestone{
			Plays: answer.Next, ListenedAt: row.ListenedAt.Unix(),
			Artist: namedItem{ID: row.ArtistID, Name: row.Artist}, Track: titled{row.TrackID, row.Title},
		}
		if row.AlbumID != nil && row.Album != nil {
			item.Album = &titled{*row.AlbumID, *row.Album}
		}
		answer.Items = append(answer.Items, item)
		answer.Next = nextMilestone(item.Plays)
		next.After, next.AfterID, next.More = &row.ListenedAt, row.ID, answer.Next-item.Plays-1
	}
	slices.Reverse(answer.Items)
	return r.JSON(http.StatusOK, answer)
}
