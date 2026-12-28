// Package imports brings listening history in from a file: our own export, ListenBrainz's, Spotify's,
// Apple Music's, or what the export tools for Last.fm write.
//
// An upload is read at once and stored as parts in one shape. The worker takes the parts one by
// one, so a large file neither holds a request open nor starts over after a restart.
package imports

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/fmtracker/femme/internal/app"
	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/compat"
	"github.com/fmtracker/femme/internal/corrections"
	"github.com/fmtracker/femme/internal/covers"
	"github.com/fmtracker/femme/internal/db"
	"github.com/fmtracker/femme/internal/logx"
	"github.com/fmtracker/femme/internal/loves"
	"github.com/fmtracker/femme/internal/scrobbles"
)

// MaxFile is the largest file in bytes.
const MaxFile = 32 * 1024 * 1024

const (
	partEntries = 500
	maxAttempts = 5
)

var errBucketUnavailable = errors.New("bucket unavailable")

// Outcome is what became of an upload.
type Outcome string

// The outcomes.
const (
	OutcomeQueued         Outcome = "queued"
	OutcomeNotAnImport    Outcome = "not_an_import"
	OutcomeTooManyEntries Outcome = "too_many_entries"
	OutcomeTooMany        Outcome = "too_many"
)

// Queue stores a file for the worker. The id is that of the import when it was queued.
func Queue(ctx context.Context, a *app.App, userID int64, file []byte) (id int64, outcome Outcome, err error) {
	a.ImportSlots.Wait()
	defer a.ImportSlots.Post()
	p, err := parse(file)
	switch {
	case errors.Is(err, errNotAnImport):
		return 0, OutcomeNotAnImport, nil
	case errors.Is(err, errTooManyEntries):
		return 0, OutcomeTooManyEntries, nil
	case err != nil:
		return 0, "", err
	}
	conn, err := a.Acquire(ctx)
	if err != nil {
		return 0, "", err
	}
	defer conn.Release()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := db.New(tx)
	if err := q.ImportsLockUser(ctx, userID); err != nil {
		return 0, "", err
	}
	id, err = q.ImportsCreate(ctx, db.ImportsCreateParams{
		UserID: userID, Total: int32(len(p.entries)) + p.ignored, Ignored: p.ignored, Waiting: int32(a.Values().ImportsWaiting),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, OutcomeTooMany, nil
	}
	if err != nil {
		return 0, "", err
	}
	seq := int32(0)
	for part := range slices.Chunk(p.entries, partEntries) {
		data, err := encodePart(part)
		if err != nil {
			return 0, "", err
		}
		if err := q.ImportsAddPart(ctx, db.ImportsAddPartParams{ImportID: id, Seq: seq, Entries: int32(len(part)), Data: data}); err != nil {
			return 0, "", err
		}
		seq++
	}
	return id, OutcomeQueued, tx.Commit(ctx)
}

// Text from a CSV file may be in another encoding, which JSON strings cannot hold. compat reads an
// array of bytes back as the string.
var anyText = json.WithMarshalers(json.MarshalToFunc(func(out *jsontext.Encoder, text string) error {
	if utf8.ValidString(text) {
		return errors.ErrUnsupported
	}
	numbers := make([]int, len(text))
	for i := range len(text) {
		numbers[i] = int(text[i])
	}
	return json.MarshalEncode(out, numbers)
}))

func encodePart(entries []entry) ([]byte, error) { return json.Marshal(entries, anyText) }

type counts struct{ accepted, duplicates, ignored int32 }

func (c *counts) add(stored bool) {
	if stored {
		c.accepted++
	} else {
		c.ignored++
	}
}

// StoreNext stores one waiting part. False when there is none. The first parts of all files go
// before any second part, so a large import does not hold up small ones.
func StoreNext(ctx context.Context, a *app.App) (bool, error) {
	part, err := a.Queries().ImportsNext(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	stored, err := storeEntries(ctx, a, part.UserID, part.Data)
	if err != nil {
		// First: a failure below would take its place, and the worker would never stop.
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		logx.Warn("imports", "import %d: %v", part.ImportID, err)
		if part.Attempts+1 < maxAttempts {
			err := a.Queries().ImportsRetryPart(ctx, part.ID)
			return err == nil, err
		}
		stored = counts{ignored: part.Entries}
	}
	conn, err := a.Acquire(ctx)
	if err != nil {
		return false, err
	}
	defer conn.Release()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := db.New(tx)
	if err := q.ImportsDeletePart(ctx, part.ID); err != nil {
		return false, err
	}
	if err := q.ImportsCount(ctx, db.ImportsCountParams{
		ID: part.ImportID, Accepted: stored.accepted, Duplicates: stored.duplicates, Ignored: stored.ignored,
	}); err != nil {
		return false, err
	}
	err = tx.Commit(ctx)
	return err == nil, err
}

// storeEntries stores a part. Storing the same entries again changes nothing, so a part cut short is
// simply taken again.
func storeEntries(ctx context.Context, a *app.App, userID int64, data []byte) (counts, error) {
	var entries []entry
	if err := compat.Unmarshal(data, &entries); err != nil {
		return counts{}, err
	}
	var stored counts
	var plays []catalog.Submission
	for _, e := range entries {
		if e.Play != nil {
			plays = append(plays, catalog.Submission(*e.Play))
		}
	}
	if len(plays) > 0 {
		outcomes, err := scrobbles.Submit(ctx, a, userID, scrobbles.SourceImport, plays)
		if err != nil {
			return counts{}, err
		}
		for _, outcome := range outcomes {
			if outcome == scrobbles.OutcomeDuplicate {
				stored.duplicates++
			} else {
				stored.add(outcome == scrobbles.OutcomeAccepted)
			}
		}
	}
	for _, e := range entries {
		var ok bool
		var err error
		switch {
		case e.Love != nil:
			ok, err = storeLove(ctx, a, userID, e.Love)
		case e.Correction != nil:
			ok, err = storeCorrection(ctx, a, userID, e.Correction)
		case e.Cover != nil:
			var outcome covers.Outcome
			outcome, err = covers.SetEncoded(ctx, a, userID, e.Cover.Name.Artist, e.Cover.Name.Title, e.Cover.Image)
			if err == nil && outcome == covers.OutcomeUnavailable {
				err = errBucketUnavailable // The part is tried again later.
			}
			ok = outcome == covers.OutcomeStored
		default:
			continue
		}
		if err != nil {
			return counts{}, err
		}
		stored.add(ok)
	}
	return stored, nil
}

func storeCorrection(ctx context.Context, a *app.App, userID int64, c *correction) (bool, error) {
	from, ok := c.From.Clean(c.Kind)
	if !ok {
		return false, nil
	}
	to, ok := c.To.Clean(c.Kind)
	if !ok {
		return false, nil
	}
	_, outcome, err := corrections.Add(ctx, a, userID, c.Kind, from, to)
	return outcome == corrections.OutcomeAdded, err
}

func storeLove(ctx context.Context, a *app.App, userID int64, l *love) (bool, error) {
	name, ok := l.Name.Clean(l.Kind)
	if !ok {
		return false, nil
	}
	now := time.Now().Unix()
	conn, err := a.Acquire(ctx)
	if err != nil {
		return false, err
	}
	defer conn.Release()
	id, err := catalog.ResolveItem(ctx, db.New(conn), l.Kind, name.Artist, name.Title)
	if err != nil {
		return false, err
	}
	lovedAt := l.LovedAt
	if lovedAt != nil && (*lovedAt <= 0 || *lovedAt > now) {
		lovedAt = nil
	}
	return loves.Set(ctx, conn, userID, l.Kind, id, true, lovedAt)
}
