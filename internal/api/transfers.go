package api

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	"github.com/fmtracker/femme/internal/app"
	"github.com/fmtracker/femme/internal/auth"
	"github.com/fmtracker/femme/internal/db"
	"github.com/fmtracker/femme/internal/imports"
	"github.com/fmtracker/femme/internal/logx"
	"github.com/fmtracker/femme/internal/objects"
)

const uploadPath = "/v1/me/imports"

func (s *Server) transferRoutes(router gin.IRoutes) {
	router.GET("/v1/me/export", s.handle(exportAll))
	router.POST(uploadPath, s.handle(startImport))
	router.GET(uploadPath, s.handle(listImports))
	router.GET(uploadPath+"/:id", s.handle(getImport))
	router.DELETE(uploadPath+"/:id", s.handle(stopImport))
}

// transfers are the exports and uploads under way. Each stays for as long as its client is slow, so
// there are few, one per user and two per address: accounts are free to make.
type transfers struct {
	mutex sync.Mutex
	taken map[int64]string // the address of each user
}

const maxTransfers = 4

func (t *transfers) take(userID int64, address string) bool {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	if _, ok := t.taken[userID]; ok || len(t.taken) == maxTransfers {
		return false
	}
	same := 0
	for _, holder := range t.taken {
		if holder == address {
			same++
		}
	}
	if same >= 2 {
		return false
	}
	if t.taken == nil {
		t.taken = map[int64]string{}
	}
	t.taken[userID] = address
	return true
}

func (t *transfers) give(userID int64) {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	delete(t.taken, userID)
}

// takeSlot answers the request itself when the user has to wait.
func (r *Request) takeSlot(userID int64) (bool, error) {
	if r.transfers.take(userID, r.ClientIP()) {
		return true, nil
	}
	r.SetHeader("Retry-After", "60")
	return false, r.Fail(CodeRateLimited, "another export or upload is running, try again later")
}

const (
	maxExport = 30 * time.Minute
	maxUpload = 5 * time.Minute
	// A client that stops reading an export loses its connection.
	exportPatience = 30 * time.Second
)

var (
	errTooSlow    = errors.New("too slow")
	errClientLeft = errors.New("the client stopped reading")
)

// exportRow is one line, and the cursor that continues after it.
type exportRow struct {
	Line string
	A    int64
	B    int64
}

// exportPage asks for one page of lines after the cursor (AfterA, AfterB).
type exportPage struct {
	UserID int64
	AfterA *int64
	AfterB *int64
	Page   int64
}

type section struct {
	page int64
	read func(context.Context, *app.App, exportPage) ([]exportRow, error)
}

// lines are the pages of a query.
func lines[P ~struct {
	UserID int64
	AfterA *int64
	AfterB *int64
	Page   int64
}, R ~struct {
	Line string
	A    int64
	B    int64
}](page int64, query func(*db.Queries, context.Context, P) ([]R, error)) section {
	return section{page, func(ctx context.Context, a *app.App, at exportPage) ([]exportRow, error) {
		found, err := query(a.Queries(), ctx, P(at))
		if err != nil {
			return nil, err
		}
		rows := make([]exportRow, len(found))
		for i, row := range found {
			rows[i] = exportRow(row)
		}
		return rows, nil
	}}
}

// images are the pages of a query whose rows also have the key and the image, which becomes the last
// field of its line. The image is wherever objects.Load finds it.
func images[P ~struct {
	UserID int64
	AfterA *int64
	AfterB *int64
	Page   int64
}, R ~struct {
	Line  string
	A     int64
	B     int64
	Key   string
	Image []byte
}](page int64, table objects.Table, query func(*db.Queries, context.Context, P) ([]R, error)) section {
	type stored struct {
		Line  string
		A     int64
		B     int64
		Key   string
		Image []byte
	}
	return section{page, func(ctx context.Context, a *app.App, at exportPage) ([]exportRow, error) {
		found, err := query(a.Queries(), ctx, P(at))
		if err != nil {
			return nil, err
		}
		rows := make([]exportRow, len(found))
		for i := range found {
			row := stored(found[i])
			image, err := objects.Load(ctx, a, table, row.Key, row.Image)
			if err != nil {
				return nil, err
			}
			rows[i] = exportRow{
				Line: strings.TrimRight(row.Line, "}") + `, "image" : "` + base64.StdEncoding.EncodeToString(image) + `"}`, A: row.A, B: row.B,
			}
		}
		return rows, nil
	}}
}

func scrobbleLines(ctx context.Context, a *app.App, at exportPage) ([]exportRow, error) {
	page := db.TransfersExportScrobblesParams{UserID: at.UserID, AfterB: at.AfterB, Page: at.Page}
	if at.AfterA != nil {
		after := time.UnixMicro(*at.AfterA).UTC()
		page.AfterA = &after
	}
	found, err := a.Queries().TransfersExportScrobbles(ctx, page)
	if err != nil {
		return nil, err
	}
	rows := make([]exportRow, len(found))
	for i, row := range found {
		rows[i] = exportRow{Line: row.Line, A: row.A.UnixMicro(), B: row.B}
	}
	return rows, nil
}

var sections = []section{
	lines(2000, (*db.Queries).TransfersExportUser),
	{2000, scrobbleLines},
	lines(2000, (*db.Queries).TransfersExportArtistLoves),
	lines(2000, (*db.Queries).TransfersExportAlbumLoves),
	lines(2000, (*db.Queries).TransfersExportTrackLoves),
	lines(2000, (*db.Queries).TransfersExportCorrections),
	// A page holds at most 8 images of 1 MB.
	images(8, objects.Covers, (*db.Queries).TransfersExportCovers),
	images(2, objects.ProfileImages, (*db.Queries).TransfersExportPictures),
	lines(2000, (*db.Queries).TransfersExportShouts),
	lines(2000, (*db.Queries).TransfersExportFollows),
	// A line holds up to 1000 tracks.
	lines(10, (*db.Queries).TransfersExportPlaylists),
	lines(2000, (*db.Queries).TransfersExportPins),
	lines(2000, (*db.Queries).TransfersExportEras),
}

func exportAll(r *Request) error {
	caller, err := r.Require(auth.AccessPrivate)
	if err != nil || caller == nil {
		return err
	}
	if ok, err := r.takeSlot(caller.UserID); err != nil || !ok {
		return err
	}
	defer r.transfers.give(caller.UserID)

	const exportType = "application/x-ndjson"
	r.SetHeader("Content-Type", exportType)
	r.SetHeader("Cache-Control", "no-store")
	r.SetHeader("Content-Disposition", fmt.Sprintf(`attachment; filename="femme-%s.jsonl"`, caller.Username))
	err = r.writeSections(caller.UserID)
	if err == nil {
		return nil
	}
	if r.sent {
		logx.Warn("transfers", "export stopped: %v", err)
		// Leaving out the last chunk tells the client that the file is not complete.
		panic(http.ErrAbortHandler)
	}
	// The error has always been sent with both types.
	r.fail500(err)
	header := r.gin.Writer.Header()
	header["Content-Type"] = append(header["Content-Type"], exportType)
	return nil
}

func (r *Request) writeSections(userID int64) error {
	start := time.Now()
	for _, section := range sections {
		at := exportPage{UserID: userID, Page: section.page}
		for {
			// No connection is held while the client reads.
			rows, err := section.read(r.Ctx, r.App, at)
			if err != nil {
				return err
			}
			if len(rows) == 0 {
				break
			}
			var text strings.Builder
			for _, row := range rows {
				text.WriteString(row.Line)
				text.WriteByte('\n')
			}
			if !r.writeChunk([]byte(text.String())) {
				return errClientLeft
			}
			if time.Since(start) > maxExport {
				return errTooSlow
			}
			if int64(len(rows)) < section.page {
				break
			}
			last := rows[len(rows)-1]
			at.AfterA, at.AfterB = &last.A, &last.B
		}
	}
	// For the end of the answer, which the server writes.
	_ = http.NewResponseController(r.gin.Writer).SetWriteDeadline(time.Now().Add(exportPatience))
	return nil
}

// writeChunk sends part of an answer without a length, and its status and headers before the first.
func (r *Request) writeChunk(data []byte) bool {
	if !r.sent {
		r.sent = true
		r.gin.Writer.Header()["Date"] = nil // the server adds none
		r.gin.Writer.WriteHeader(r.status)
	}
	written := r.write(data, exportPatience)
	r.gin.Writer.Flush()
	return written
}

type importStatus struct {
	ID         int64  `json:"id"`
	CreatedAt  int64  `json:"created_at"`
	FinishedAt *int64 `json:"finished_at"`
	Total      int32  `json:"total"`
	Accepted   int32  `json:"accepted"`
	Duplicates int32  `json:"duplicates"`
	Ignored    int32  `json:"ignored"`
}

func startImport(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if err != nil || caller == nil {
		return err
	}
	if ok, err := r.takeSlot(caller.UserID); err != nil || !ok {
		return err
	}
	defer r.transfers.give(caller.UserID)
	if !r.App.Values().Imports {
		r.discardUpload()
		return r.TurnedOff("imports")
	}
	if r.gin.Request.ContentLength > imports.MaxFile {
		r.discardUpload()
		return r.Fail(CodeTooLarge, "a file is at most 32 MB, send it in pieces")
	}

	file := r.Body()
	if file == nil {
		if file, err = r.readUpload(); err != nil {
			return r.Fail(CodeInvalidRequest, "the upload was cut off or too slow")
		}
	}
	id, outcome, err := imports.Queue(r.Ctx, r.App, caller.UserID, file)
	if err != nil {
		return err
	}
	switch outcome {
	case imports.OutcomeNotAnImport:
		return r.Fail(CodeInvalidRequest, "nothing to import: expected an export from femme, ListenBrainz or Last.fm, Spotify's extended streaming history, or Apple Music's Play History Daily Tracks. From Last.fm, loved tracks and a history without any album must be JSON")
	case imports.OutcomeTooManyEntries:
		return r.Fail(CodeTooLarge, "a file holds at most 500,000 entries, send a larger one in parts")
	case imports.OutcomeTooMany:
		return r.Fail(CodeRateLimited, "%d imports are waiting already, try again when one is done", r.App.Values().ImportsWaiting)
	}
	return r.answerImport(http.StatusAccepted, caller.UserID, id)
}

// readPart reads some of an upload that readBody left on the connection.
func (r *Request) readPart(buffer []byte, patience time.Duration) (int, error) {
	if err := http.NewResponseController(r.gin.Writer).SetReadDeadline(time.Now().Add(patience)); err != nil {
		return 0, err
	}
	return r.gin.Request.Body.Read(buffer)
}

// discardUpload: most clients read the answer only after sending everything, and see a broken
// connection when it closes before that. This waits for the rest, but not for long.
func (r *Request) discardUpload() {
	if r.Body() != nil {
		return
	}
	start := time.Now()
	buffer := make([]byte, 16*1024)
	for {
		_, err := r.readPart(buffer, 5*time.Second)
		if errors.Is(err, io.EOF) {
			return
		}
		if err == nil && time.Since(start) > 10*time.Second {
			err = errTooSlow
		}
		if err != nil {
			logx.Info("transfers", "upload refused: %v", err)
			return
		}
	}
}

func (r *Request) readUpload() ([]byte, error) {
	file := make([]byte, r.gin.Request.ContentLength)
	start := time.Now()
	for length := 0; length < len(file); {
		read, err := r.readPart(file[length:], 10*time.Second)
		length += read
		if err != nil && length < len(file) {
			return nil, err
		}
		if time.Since(start) > maxUpload {
			return nil, errTooSlow
		}
	}
	return file, nil
}

func (r *Request) answerImport(status int, userID, id int64) error {
	found, err := r.App.Queries().TransfersImport(r.Ctx, db.TransfersImportParams{ID: id, UserID: userID})
	if errors.Is(err, pgx.ErrNoRows) {
		return r.Fail(CodeNotFound, "no such import")
	}
	if err != nil {
		return err
	}
	return r.JSON(status, importStatus(found))
}

func listImports(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if err != nil || caller == nil {
		return err
	}
	found, err := r.App.Queries().TransfersImports(r.Ctx, caller.UserID)
	if err != nil {
		return err
	}
	var list struct {
		Imports []importStatus `json:"imports"`
	}
	for _, row := range found {
		list.Imports = append(list.Imports, importStatus(row))
	}
	return r.JSON(http.StatusOK, list)
}

func getImport(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if err != nil || caller == nil {
		return err
	}
	id, ok := r.ID("id")
	if !ok {
		return r.Fail(CodeNotFound, "no such import")
	}
	return r.answerImport(http.StatusOK, caller.UserID, id)
}

func stopImport(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if err != nil || caller == nil {
		return err
	}
	id, ok := r.ID("id")
	if !ok {
		return r.Fail(CodeNotFound, "no such import")
	}
	stopped, err := r.App.Queries().TransfersStopImport(r.Ctx, db.TransfersStopImportParams{ID: id, UserID: caller.UserID})
	if err != nil {
		return err
	}
	if stopped != 1 {
		return r.Fail(CodeNotFound, "no such import")
	}
	r.Status(http.StatusNoContent)
	return nil
}
