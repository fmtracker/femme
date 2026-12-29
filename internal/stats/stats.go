// Package stats computes listening statistics from the scrobbles on every request.
package stats

import (
	"context"

	"github.com/fmtracker/femme/internal/db"
)

// Range is a half-open span of Unix seconds, seen from the calendar of TZ, which only Summarize and
// Activity need.
type Range struct {
	From, To *int64
	TZ       string
}

// Totals are the plays of a user in a range, and how long they took.
func Totals(ctx context.Context, q *db.Queries, userID int64, span Range) (db.StatsTotalsRow, error) {
	return q.StatsTotals(ctx, db.StatsTotalsParams{UserID: userID, From: span.From, To: span.To})
}

// Summary describes a user's listening in a range.
type Summary struct {
	Plays                int64  `json:"plays"`
	ListeningMs          int64  `json:"listening_ms"`
	UnknownDurationPlays int64  `json:"unknown_duration_plays"`
	Artists              int64  `json:"artists"`
	Albums               int64  `json:"albums"`
	Tracks               int64  `json:"tracks"`
	FirstAt              *int64 `json:"first_at"`
	LastAt               *int64 `json:"last_at"`
	LongestStreakDays    int64  `json:"longest_streak_days"`
	CurrentStreakDays    int64  `json:"current_streak_days"`
}

// Summarize counts what the user played and on how many days in a row.
func Summarize(ctx context.Context, q *db.Queries, userID int64, span Range) (Summary, error) {
	counts, err := q.StatsCounts(ctx, db.StatsCountsParams{UserID: userID, From: span.From, To: span.To})
	if err != nil {
		return Summary{}, err
	}
	streaks, err := q.StatsStreaks(ctx, db.StatsStreaksParams{UserID: userID, From: span.From, To: span.To, Tz: span.TZ})
	if err != nil {
		return Summary{}, err
	}
	return Summary{
		Plays:                counts.Plays,
		ListeningMs:          counts.ListeningMs,
		UnknownDurationPlays: counts.UnknownDurationPlays,
		Artists:              counts.Artists,
		Albums:               counts.Albums,
		Tracks:               counts.Tracks,
		FirstAt:              counts.FirstAt,
		LastAt:               counts.LastAt,
		LongestStreakDays:    streaks.Longest,
		CurrentStreakDays:    streaks.Current,
	}, nil
}

// Kind is what a top list ranks.
type Kind string

// The kinds.
const (
	Artists   Kind = "artists"
	Albums    Kind = "albums"
	Tracks    Kind = "tracks"
	Genres    Kind = "genres"
	Countries Kind = "countries"
	Years     Kind = "years"
)

// Item is one entry of a top list. Only albums and tracks have an artist, and countries have no id.
type Item struct {
	ID                   *int64  `json:"id,omitzero"`
	Name                 string  `json:"name"`
	Artist               *string `json:"artist,omitzero"`
	Plays                int64   `json:"plays"`
	ListeningMs          int64   `json:"listening_ms"`
	UnknownDurationPlays int64   `json:"unknown_duration_plays"`
}

// Top returns what the user played most. It has nothing for a kind that does not exist.
func Top(ctx context.Context, q *db.Queries, userID int64, span Range, kind Kind, limit, offset int64) ([]Item, error) {
	p := db.StatsTopArtistsParams{UserID: userID, From: span.From, To: span.To, Limit: limit, Offset: offset}
	switch kind {
	case Artists:
		return ranked(q.StatsTopArtists(ctx, p))
	case Albums:
		return ranked(q.StatsTopAlbums(ctx, db.StatsTopAlbumsParams(p)))
	case Tracks:
		return TopTracks(ctx, q, userID, span, nil, limit, offset)
	case Genres:
		return ranked(q.StatsTopGenres(ctx, db.StatsTopGenresParams(p)))
	case Years:
		return ranked(q.StatsTopYears(ctx, db.StatsTopYearsParams(p)))
	case Countries:
		rows, err := q.StatsTopCountries(ctx, db.StatsTopCountriesParams(p))
		items := make([]Item, len(rows))
		for i, row := range rows {
			items[i] = Item{Name: row.Name, Plays: row.Plays, ListeningMs: row.ListeningMs, UnknownDurationPlays: row.UnknownDurationPlays}
		}
		return items, err
	}
	return nil, nil
}

// TopTracks returns the tracks the user played most, of one artist or of all.
func TopTracks(ctx context.Context, q *db.Queries, userID int64, span Range, artist *int64, limit, offset int64) ([]Item, error) {
	return ranked(q.StatsTopTracks(ctx, db.StatsTopTracksParams{UserID: userID, From: span.From, To: span.To, Artist: artist, Limit: limit, Offset: offset}))
}

func ranked[R db.StatsTopArtistsRow | db.StatsTopAlbumsRow | db.StatsTopTracksRow | db.StatsTopGenresRow | db.StatsTopYearsRow](rows []R, err error) ([]Item, error) {
	items := make([]Item, len(rows))
	for i := range rows {
		row := db.StatsTopArtistsRow(rows[i])
		items[i] = Item{&row.ID, row.Name, row.Artist, row.Plays, row.ListeningMs, row.UnknownDurationPlays}
	}
	return items, err
}

// BucketKind is the part of the calendar plays are counted by.
type BucketKind string

// The bucket kinds.
const (
	Day       BucketKind = "day"
	Week      BucketKind = "week"
	Month     BucketKind = "month"
	HourOfDay BucketKind = "hour_of_day"
	Weekday   BucketKind = "weekday"
)

// IsNumber is whether the labels are numbers.
func (k BucketKind) IsNumber() bool { return k == HourOfDay || k == Weekday }

// Bucket is one part of the calendar and what was played in it.
type Bucket struct {
	Bucket               string `json:"bucket"`
	Plays                int64  `json:"plays"`
	ListeningMs          int64  `json:"listening_ms"`
	UnknownDurationPlays int64  `json:"unknown_duration_plays"`
}

// Activity returns the non-empty buckets in calendar order, by local time in span.TZ. Weeks start on
// Monday, weekday 1. It has nothing for a kind that does not exist.
func Activity(ctx context.Context, q *db.Queries, userID int64, span Range, kind BucketKind) ([]Bucket, error) {
	p := db.StatsActivityDayParams{UserID: userID, From: span.From, To: span.To, Tz: span.TZ}
	switch kind {
	case Day:
		return buckets(q.StatsActivityDay(ctx, p))
	case Week:
		return buckets(q.StatsActivityWeek(ctx, db.StatsActivityWeekParams(p)))
	case Month:
		return buckets(q.StatsActivityMonth(ctx, db.StatsActivityMonthParams(p)))
	case HourOfDay:
		return buckets(q.StatsActivityHourOfDay(ctx, db.StatsActivityHourOfDayParams(p)))
	case Weekday:
		return buckets(q.StatsActivityWeekday(ctx, db.StatsActivityWeekdayParams(p)))
	}
	return nil, nil
}

func buckets[R db.StatsActivityDayRow | db.StatsActivityWeekRow | db.StatsActivityMonthRow | db.StatsActivityHourOfDayRow | db.StatsActivityWeekdayRow](rows []R, err error) ([]Bucket, error) {
	found := make([]Bucket, len(rows))
	for i := range rows {
		found[i] = Bucket(rows[i])
	}
	return found, err
}
