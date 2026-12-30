package api

import (
	"net/http"

	"github.com/gin-gonic/gin"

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
	rows, err := r.App.Queries().MilestonesOf(r.Ctx, db.MilestonesOfParams{UserID: user.ID, Steps: milestoneSteps, Every: milestoneEvery})
	if err != nil {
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
	}{Next: nextMilestone(0)}
	answer.Items = each(rows, func(row db.MilestonesOfRow) milestone {
		item := milestone{
			Plays: row.Plays, ListenedAt: row.ListenedAt.Unix(),
			Artist: namedItem{ID: row.ArtistID, Name: row.Artist}, Track: titled{row.TrackID, row.Title},
		}
		if row.AlbumID != nil && row.Album != nil {
			item.Album = &titled{*row.AlbumID, *row.Album}
		}
		return item
	})
	if len(rows) > 0 {
		answer.Next = nextMilestone(rows[0].Plays)
	}
	return r.JSON(http.StatusOK, answer)
}
