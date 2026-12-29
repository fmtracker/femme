package objects_test

import (
	"context"
	"encoding/hex"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/fmtracker/femme/internal/apptest"
	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/config"
	"github.com/fmtracker/femme/internal/covers"
	"github.com/fmtracker/femme/internal/objects"
	"github.com/fmtracker/femme/internal/profiles"
	"github.com/fmtracker/femme/internal/scrobbles"
)

const (
	png  = "\x89PNG\r\n\x1a\n-pixels"
	jpeg = "\xff\xd8\xff-pixels"
)

// bucket checks what a real service would, except the signature itself, which package s3 compares with
// another implementation.
type bucket struct {
	mutex   sync.Mutex
	objects map[string]string
	types   map[string]string
	down    bool
}

func (b *bucket) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mutex.Lock()
	defer b.mutex.Unlock()
	body, _ := io.ReadAll(r.Body)
	digest := objects.DigestOf(body)
	name, ok := strings.CutPrefix(r.URL.Path, "/images/")
	switch {
	case b.down:
		w.WriteHeader(http.StatusServiceUnavailable)
	case !ok, !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=id/"), r.Header.Get("X-Amz-Content-Sha256") != hex.EncodeToString(digest[:]):
		w.WriteHeader(http.StatusForbidden)
	case r.Method == http.MethodPut:
		b.objects[name], b.types[name] = string(body), r.Header.Get("Content-Type")
	case r.Method == http.MethodDelete:
		delete(b.objects, name)
		w.WriteHeader(http.StatusNoContent)
	case b.objects[name] == "":
		w.WriteHeader(http.StatusNotFound)
	default:
		_, _ = io.WriteString(w, b.objects[name])
	}
}

func (b *bucket) stored() map[string]string {
	b.mutex.Lock()
	defer b.mutex.Unlock()
	return maps.Clone(b.objects)
}

func (b *bucket) setDown(down bool) {
	b.mutex.Lock()
	defer b.mutex.Unlock()
	b.down = down
}

func startBucket(t *testing.T) (*bucket, *config.Bucket) {
	b := &bucket{objects: map[string]string{}, types: map[string]string{}}
	server := httptest.NewServer(b)
	t.Cleanup(server.Close)
	return b, &config.Bucket{Endpoint: server.URL, Name: "images", Region: "us-east-1", AccessKey: "id", SecretKey: "secret"}
}

func setAvatar(t *testing.T, a *apptest.App, user int64, image string, want profiles.Outcome) {
	t.Helper()
	if got, err := profiles.Set(t.Context(), a.App, user, profiles.Avatar, []byte(image)); err != nil || got != want {
		t.Fatalf("got %s, %v; want %s", got, err, want)
	}
}

// setCover gives the only play of the user a cover.
func setCover(t *testing.T, a *apptest.App, user int64, image string, want covers.Outcome) {
	t.Helper()
	if _, err := scrobbles.Submit(t.Context(), a.App, user, scrobbles.SourceNative, []catalog.Submission{{Artist: "A", Title: "T", ListenedAt: 1_700_000_000}}); err != nil {
		t.Fatal(err)
	}
	if got, err := covers.Set(t.Context(), a.App, user, a.Count("select id from tracks"), []byte(image)); err != nil || got != want {
		t.Fatalf("got %s, %v; want %s", got, err, want)
	}
}

func row(t *testing.T, a *apptest.App, table objects.Table) (key string, image []byte) {
	t.Helper()
	if err := a.Pool.QueryRow(t.Context(), "select key, image from "+string(table)).Scan(&key, &image); err != nil {
		t.Fatal(err)
	}
	return key, image
}

func expectImage(t *testing.T, a *apptest.App, table objects.Table, want string) {
	t.Helper()
	key, image := row(t, a, table)
	if got, err := objects.Load(t.Context(), a.App, table, key, image); err != nil || string(got) != want {
		t.Fatalf("got %q, %v; want %q", got, err, want)
	}
}

func tidy(t *testing.T, a *apptest.App, tidier *objects.Tidier) {
	t.Helper()
	for worked := true; worked; {
		var err error
		if worked, err = tidier.Tick(t.Context(), a.App); err != nil {
			t.Fatal(err)
		}
	}
}

const inRows = "select count(image) from (select image from covers union all select image from profile_images) i"

func TestImagesGoToTheBucketAndAreServedReplacedAndDeletedThere(t *testing.T) {
	b, c := startBucket(t)
	a := apptest.Start(t, func(all *config.Config) { all.S3 = c })
	user := a.User("ada")
	setAvatar(t, a, user, png, profiles.Stored)
	setCover(t, a, user, jpeg, covers.OutcomeStored)
	first, _ := row(t, a, objects.ProfileImages)
	cover, _ := row(t, a, objects.Covers)
	if stored := b.stored(); len(stored) != 2 || stored["profiles/"+first] != png || stored["covers/"+cover] != jpeg || b.types["profiles/"+first] != "image/png" {
		t.Fatalf("the bucket has %q", stored)
	}
	a.Expect(0, inRows)
	a.Expect(0, "select count(*) from unused_objects")
	expectImage(t, a, objects.ProfileImages, png)
	expectImage(t, a, objects.Covers, jpeg)

	// The same image is not sent again; another one replaces it.
	setAvatar(t, a, user, png, profiles.Stored)
	if again, _ := row(t, a, objects.ProfileImages); again != first {
		t.Error("the same image has another address")
	}
	setAvatar(t, a, user, jpeg, profiles.Stored)
	var tidier objects.Tidier
	tidy(t, a, &tidier)
	if stored := b.stored(); len(stored) != 2 || stored["profiles/"+first] != "" {
		t.Errorf("the bucket has %q", stored)
	}
	expectImage(t, a, objects.ProfileImages, jpeg)

	// Deleting the account goes through no code of ours that knows of images.
	a.Exec("delete from users")
	tidy(t, a, &tidier)
	if stored := b.stored(); len(stored) != 0 {
		t.Errorf("the bucket has %q", stored)
	}
	a.Expect(0, "select count(*) from unused_objects")
}

func TestWorkerMovesImagesFromTheDatabaseToANewBucket(t *testing.T) {
	b, c := startBucket(t)
	a := apptest.Start(t, nil)
	user := a.User("ada")
	setAvatar(t, a, user, png, profiles.Stored)
	setCover(t, a, user, jpeg, covers.OutcomeStored)
	a.Expect(2, inRows)

	a.Config.S3 = c
	tidy(t, a, new(objects.Tidier))
	if stored := b.stored(); len(stored) != 2 {
		t.Errorf("the bucket has %q", stored)
	}
	a.Expect(0, inRows)
	a.Expect(0, "select count(*) from unused_objects")
	expectImage(t, a, objects.ProfileImages, png)
	expectImage(t, a, objects.Covers, jpeg)
}

func TestWhileTheBucketIsDownNothingIsLostAndWhatWasHalfStoredGoesLater(t *testing.T) {
	b, c := startBucket(t)
	a := apptest.Start(t, func(all *config.Config) { all.S3 = c })
	user := a.User("ada")
	setAvatar(t, a, user, png, profiles.Stored)
	before, _ := row(t, a, objects.ProfileImages)

	b.setDown(true)
	setAvatar(t, a, user, jpeg, profiles.Unavailable)
	setCover(t, a, user, jpeg, covers.OutcomeUnavailable)
	if _, err := objects.Load(t.Context(), a.App, objects.ProfileImages, before, nil); !objects.IsOutage(err) {
		t.Errorf("loading during the outage: %v", err)
	}
	var tidier objects.Tidier
	a.Exec("insert into unused_objects (name, delete_after) values ('covers/x', now())")
	if _, err := tidier.Tick(t.Context(), a.App); !objects.IsOutage(err) {
		t.Errorf("tidying during the outage: %v", err)
	}

	b.setDown(false)
	// The bucket is left alone for a while.
	if worked, err := tidier.Tick(t.Context(), a.App); worked || err != nil {
		t.Errorf("tidied %t, %v right after a failure", worked, err)
	}
	if after, _ := row(t, a, objects.ProfileImages); after != before {
		t.Error("the picture changed")
	}
	expectImage(t, a, objects.ProfileImages, png)
	a.Expect(2, "select count(*) from unused_objects where delete_after > now()")
	a.Exec("update unused_objects set delete_after = now()")
	tidy(t, a, new(objects.Tidier))
	a.Expect(0, "select count(*) from unused_objects")
	if stored := b.stored(); len(stored) != 1 {
		t.Errorf("the bucket has %q", stored)
	}
}

func TestOnlyFailuresOfTheBucketAreOutages(t *testing.T) {
	if objects.IsOutage(context.Canceled) || !objects.IsOutage(objects.ErrBucketNotConfigured) {
		t.Error("wrong errors")
	}
}

func TestCoversAreNoGIF(t *testing.T) {
	if objects.CoverType([]byte("GIF89a")) != "" || objects.CoverType([]byte(png)) != "image/png" {
		t.Error("wrong types")
	}
}

func TestImageTypes(t *testing.T) {
	for body, want := range map[string]string{
		png: "image/png", jpeg: "image/jpeg", "RIFF\x01\x02\x03\x04WEBP": "image/webp", "RIFF\x01\x02\x03\x04WAVE": "", "RIFF\x01\x02\x03\x04WEB": "",
		"": "", "\xff\xd8": "", "<svg/>": "",
		"GIF89a\x01": "image/gif", "GIF87a\x01": "image/gif", "GIF88a\x01": "", "GIF": "",
	} {
		if got := objects.ImageType([]byte(body)); got != want {
			t.Errorf("%q is %q, want %q", body, got, want)
		}
	}
}
