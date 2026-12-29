// Package objects says where images users sent are kept: in the bucket when one is configured, else in
// their row, whose image is null while the bucket has it. The rest of the code never needs to know which.
package objects

import (
	"context"
	"crypto/sha256"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/fmtracker/femme/internal/app"
	"github.com/fmtracker/femme/internal/config"
	"github.com/fmtracker/femme/internal/db"
	"github.com/fmtracker/femme/internal/logx"
	"github.com/fmtracker/femme/internal/s3"
	"github.com/fmtracker/femme/internal/upstream"
)

// Table is where the row of an image is.
type Table string

// The tables with images of users.
const (
	Covers        Table = "covers"
	ProfileImages Table = "profile_images"
)

// objectName matches the triggers of migration 17.
func (t Table) objectName(key string) string {
	if t == Covers {
		return "covers/" + key
	}
	return "profiles/" + key
}

// maxObject is far above any image we take, for one that something else put there.
const maxObject = 4 * 1024 * 1024

// ErrBucketNotConfigured is an image in a bucket this process does not know.
var ErrBucketNotConfigured = errors.New("BucketNotConfigured")

const gif = "image/gif"

// ImageType is what the bytes are, whatever the server called them; empty for anything but JPEG,
// PNG, WebP and GIF.
func ImageType(body []byte) string {
	switch s := string(body[:min(len(body), 12)]); {
	case strings.HasPrefix(s, "\xff\xd8\xff"):
		return "image/jpeg"
	case strings.HasPrefix(s, "\x89PNG\r\n\x1a\n"):
		return "image/png"
	case len(s) == 12 && s[:4] == "RIFF" && s[8:] == "WEBP":
		return "image/webp"
	case strings.HasPrefix(s, "GIF87a"), strings.HasPrefix(s, "GIF89a"):
		return gif
	}
	return ""
}

// CoverType is ImageType for covers, which are no GIF: players show them too.
func CoverType(body []byte) string {
	if contentType := ImageType(body); contentType != gif {
		return contentType
	}
	return ""
}

// DigestOf tells whether two images are the same.
func DigestOf(image []byte) [32]byte { return sha256.Sum256(image) }

// IsOutage reports whether Store or Load failed because of the bucket. Says so in the log.
func IsOutage(err error) bool {
	for _, outage := range []error{upstream.ErrNotFound, upstream.ErrBusy, upstream.ErrUnavailable, upstream.ErrBadResponse, ErrBucketNotConfigured} {
		if errors.Is(err, outage) {
			logx.Warn("objects", "the bucket is not usable: %v", err)
			return true
		}
	}
	return false
}

// Store stores the image and returns what its row holds as image, nil when the bucket has it. Do not
// hold a connection: this waits for the bucket. The row's transaction then calls Claim; without that
// the worker deletes the object.
func Store(ctx context.Context, a *app.App, table Table, key string, image []byte) ([]byte, error) {
	if a.Config.S3 == nil {
		return image, nil
	}
	return nil, upload(ctx, a, a.Config.S3, table, key, image)
}

func upload(ctx context.Context, a *app.App, bucket *config.Bucket, table Table, key string, image []byte) error {
	name := table.objectName(key)
	// First, so that stopping at any point leaves nothing behind for good.
	if err := a.Queries().ObjectsWillStore(ctx, name); err != nil {
		return err
	}
	contentType := ImageType(image)
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	return s3.Put(ctx, a.HTTP, bucket, name, contentType, image)
}

// Claim is part of the transaction that stores the row.
func Claim(ctx context.Context, q *db.Queries, table Table, key string) error {
	return q.ObjectsForget(ctx, table.objectName(key))
}

// Load returns the image of a row. Do not hold a connection.
func Load(ctx context.Context, a *app.App, table Table, key string, image []byte) ([]byte, error) {
	if image != nil {
		return image, nil
	}
	if a.Config.S3 == nil {
		return nil, ErrBucketNotConfigured
	}
	return s3.Get(ctx, a.HTTP, a.Config.S3, table.objectName(key), maxObject)
}

// Tidier is the worker's part: it moves images from their rows to the bucket, and deletes unused objects.
type Tidier struct {
	// pausedUntil is set after a failure, to leave the bucket alone for a while.
	pausedUntil time.Time
}

const pause = 60 * time.Second

// Tick reports whether there was something to do.
func (t *Tidier) Tick(ctx context.Context, a *app.App) (bool, error) {
	bucket, now := a.Config.S3, time.Now()
	if bucket == nil || now.Before(t.pausedUntil) {
		return false, nil
	}
	worked, err := tidy(ctx, a, bucket)
	if err != nil && ctx.Err() == nil {
		t.pausedUntil = now.Add(pause)
	}
	return worked, err
}

func tidy(ctx context.Context, a *app.App, bucket *config.Bucket) (bool, error) {
	worked := false
	for _, table := range []Table{Covers, ProfileImages} {
		moved, err := move(ctx, a, bucket, table)
		if err != nil {
			return false, err
		}
		worked = worked || moved
	}
	unused, err := a.Queries().ObjectsUnused(ctx)
	if err != nil {
		return false, err
	}
	for _, name := range unused {
		if err := s3.Delete(ctx, a.HTTP, bucket, name); err != nil {
			return false, err
		}
		if err := a.Queries().ObjectsForget(ctx, name); err != nil {
			return false, err
		}
	}
	return worked || len(unused) > 0, nil
}

func move(ctx context.Context, a *app.App, bucket *config.Bucket, table Table) (bool, error) {
	row, err := inRow(ctx, a.Queries(), table)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := upload(ctx, a, bucket, table, row.Key, row.Image); err != nil {
		return false, err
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
	empty := q.ObjectsEmptyCover
	if table == ProfileImages {
		empty = q.ObjectsEmptyProfileImage
	}
	emptied, err := empty(ctx, row.Key)
	if err != nil {
		return false, err
	}
	// Replaced or deleted since: the object stays unused.
	if emptied == 1 {
		if err := Claim(ctx, q, table, row.Key); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	logx.Info("objects", "moved %s to the bucket", table.objectName(row.Key))
	return true, nil
}

func inRow(ctx context.Context, q *db.Queries, table Table) (db.ObjectsCoverInRowRow, error) {
	if table == Covers {
		return q.ObjectsCoverInRow(ctx)
	}
	row, err := q.ObjectsProfileImageInRow(ctx)
	return db.ObjectsCoverInRowRow(row), err
}
