package api

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	"github.com/fmtracker/femme/internal/auth"
	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/corrections"
	"github.com/fmtracker/femme/internal/db"
)

func (s *Server) correctionRoutes(router gin.IRoutes) {
	router.POST("/v1/me/corrections", s.handle(addCorrection))
	router.GET("/v1/me/corrections", s.handle(listCorrections))
	router.DELETE("/v1/me/corrections/:id", s.handle(removeCorrection))
}

type correction struct {
	ID   int64            `json:"id"`
	Kind string           `json:"kind"`
	From corrections.Name `json:"from"`
	To   corrections.Name `json:"to"`
}

func correctionOf(row db.ApiCorrectionsListRow) correction {
	return correction{
		ID: row.ID, Kind: row.Kind,
		From: corrections.Name{Artist: row.FromArtist, Title: row.FromTitle},
		To:   corrections.Name{Artist: row.ToArtist, Title: row.ToTitle},
	}
}

func addCorrection(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if err != nil || caller == nil {
		return err
	}
	var body struct {
		Kind catalog.Kind     `json:"kind"`
		From corrections.Name `json:"from"`
		To   corrections.Name `json:"to"`
	}
	if !r.Parse(&body) {
		return r.Fail(CodeInvalidRequest, "expected kind (artists, albums or tracks), from and to")
	}
	from, validFrom := body.From.Clean(body.Kind)
	to, validTo := body.To.Clean(body.Kind)
	if !validFrom || !validTo {
		return r.Fail(CodeInvalidRequest, "names are 1 to 800 bytes of text; an album or track has an artist and a title, an artist has no title")
	}
	id, outcome, err := corrections.Add(r.Ctx, r.App, caller.UserID, body.Kind, from, to)
	if err != nil {
		return err
	}
	switch outcome {
	case corrections.OutcomeSameName:
		return r.Fail(CodeInvalidRequest, "that is the same name already; case and spaces make no difference")
	case corrections.OutcomeFull:
		return r.Fail(CodeInvalidRequest, "at most %d corrections", r.App.Values().CorrectionsPerUser)
	}
	// As stored: an artist corrected before is named by its right name.
	row, err := r.App.Queries().ApiCorrectionsGet(r.Ctx, db.ApiCorrectionsGetParams{UserID: caller.UserID, ID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return r.Fail(CodeNotFound, "the correction was removed meanwhile")
	}
	if err != nil {
		return err
	}
	return r.JSON(http.StatusCreated, correctionOf(db.ApiCorrectionsListRow(row)))
}

func listCorrections(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if err != nil || caller == nil {
		return err
	}
	rows, err := r.App.Queries().ApiCorrectionsList(r.Ctx, caller.UserID)
	if err != nil {
		return err
	}
	var answer struct {
		Corrections []correction `json:"corrections"`
	}
	answer.Corrections = make([]correction, len(rows))
	for i, row := range rows {
		answer.Corrections[i] = correctionOf(row)
	}
	return r.JSON(http.StatusOK, answer)
}

func removeCorrection(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if err != nil || caller == nil {
		return err
	}
	id, ok := r.ID("id")
	if !ok {
		return r.Fail(CodeNotFound, "no such correction")
	}
	conn, err := r.App.Acquire(r.Ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	removed, err := corrections.Remove(r.Ctx, conn, caller.UserID, id)
	if err != nil {
		return err
	}
	if !removed {
		return r.Fail(CodeNotFound, "no such correction")
	}
	r.Status(http.StatusNoContent)
	return nil
}
