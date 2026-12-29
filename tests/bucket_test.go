package tests

import (
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/fmtracker/femme/internal/config"
	"github.com/fmtracker/femme/internal/objects"
)

const (
	pngPixels  = "\x89PNG\r\n\x1a\n-pixels"
	jpegPixels = "\xff\xd8\xff-pixels"
)

// bucket checks what a real service would, except the signature itself, which package s3 compares with
// another implementation.
type bucket struct {
	mutex   sync.Mutex
	objects map[string]string
	down    bool
}

func (b *bucket) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mutex.Lock()
	defer b.mutex.Unlock()
	body, _ := io.ReadAll(r.Body)
	digest := objects.DigestOf(body)
	name, ok := strings.CutPrefix(r.URL.Path, "/images/")
	stored, exists := b.objects[name]
	switch {
	case b.down:
		w.WriteHeader(http.StatusServiceUnavailable)
	case !ok, !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=id/"), r.Header.Get("X-Amz-Content-Sha256") != hex.EncodeToString(digest[:]):
		w.WriteHeader(http.StatusForbidden)
	case r.Method == http.MethodPut:
		b.objects[name] = string(body)
	case r.Method == http.MethodDelete:
		delete(b.objects, name)
		w.WriteHeader(http.StatusNoContent)
	case !exists:
		w.WriteHeader(http.StatusNotFound)
	default:
		_, _ = io.WriteString(w, stored)
	}
}

func (b *bucket) count() int {
	b.mutex.Lock()
	defer b.mutex.Unlock()
	return len(b.objects)
}

func (b *bucket) setDown(down bool) {
	b.mutex.Lock()
	defer b.mutex.Unlock()
	b.down = down
}

func startBucket(t *testing.T) (*bucket, *config.Bucket) {
	b := &bucket{objects: map[string]string{}}
	service := httptest.NewServer(b)
	t.Cleanup(service.Close)
	return b, &config.Bucket{Endpoint: service.URL, Name: "images", Region: "us-east-1", AccessKey: "id", SecretKey: "secret"}
}

func (s *server) putImage(status int, path, token, image string) {
	s.t.Helper()
	s.want(status, s.request(http.MethodPut, path, image, "Authorization: Bearer "+token))
}

// avatarPath is where the picture of ada is.
func (s *server) avatarPath() string {
	s.t.Helper()
	avatar := parse[struct {
		Avatar *string `json:"avatar"`
	}](s.t, s.want(200, s.request(http.MethodGet, "/v1/users/ada", ""))).Avatar
	if avatar == nil {
		s.t.Fatal("no avatar")
	}
	return *avatar
}

// coverPath is where the cover of the last play of ada is.
func (s *server) coverPath() string {
	s.t.Helper()
	plays := parse[struct {
		Scrobbles []struct {
			Cover *string `json:"cover"`
		} `json:"scrobbles"`
	}](s.t, s.want(200, s.request(http.MethodGet, "/v1/users/ada/scrobbles", ""))).Scrobbles
	if len(plays) == 0 || plays[0].Cover == nil {
		s.t.Fatal("no cover")
	}
	return *plays[0].Cover
}

func (s *server) expectImage(path, want string) response {
	s.t.Helper()
	shown := s.want(200, s.request(http.MethodGet, path, ""))
	equal(s.t, want, shown.body)
	return shown
}

func (s *server) tidy(tidier *objects.Tidier) {
	s.t.Helper()
	for worked := true; worked; {
		var err error
		if worked, err = tidier.Tick(s.t.Context(), s.App.App); err != nil {
			s.t.Fatal(err)
		}
	}
}

const (
	imagesInRows = "select count(image) from (select image from covers union all select image from profile_images) i"
	unusedImages = "select count(*) from unused_objects"
)

var onePlay = object{"scrobbles": []object{{"artist": "A", "title": "T", "listened_at": 1_700_000_000}}}

func TestImagesGoToTheBucketAndAreServedReplacedAndDeletedThere(t *testing.T) {
	stored, c := startBucket(t)
	s := start(t, func(all *config.Config) { all.S3 = c })
	user := s.user("ada")
	s.want(200, s.json(http.MethodPost, "/v1/scrobbles", user.token, onePlay))
	s.putImage(204, "/v1/me/avatar", user.token, pngPixels)
	s.putImage(204, "/v1/me/covers/1", user.token, jpegPixels)
	equal(t, 2, stored.count())
	s.Expect(0, imagesInRows)
	s.Expect(0, unusedImages)

	first := s.avatarPath()
	equal(t, "image/png", s.expectImage(first, pngPixels).header("Content-Type"))
	s.expectImage(s.coverPath(), jpegPixels)
	exported := s.want(200, s.json(http.MethodGet, "/v1/me/export", user.token, nil)).body
	for _, image := range []string{pngPixels, jpegPixels} {
		contains(t, exported, base64.StdEncoding.EncodeToString([]byte(image)))
	}

	// The same image is not sent again; another one replaces it.
	s.putImage(204, "/v1/me/avatar", user.token, pngPixels)
	equal(t, first, s.avatarPath())
	s.putImage(204, "/v1/me/avatar", user.token, jpegPixels)
	var tidier objects.Tidier
	s.tidy(&tidier)
	equal(t, 2, stored.count())
	s.expectImage(s.avatarPath(), jpegPixels)

	// Deleting the account goes through no code of ours that knows of images.
	s.Exec("delete from users")
	s.tidy(&tidier)
	equal(t, 0, stored.count())
	s.Expect(0, unusedImages)
}

func TestTheWorkerMovesImagesFromTheDatabaseToANewBucket(t *testing.T) {
	stored, c := startBucket(t)
	s := start(t, nil)
	user := s.user("ada")
	s.want(200, s.json(http.MethodPost, "/v1/scrobbles", user.token, onePlay))
	s.putImage(204, "/v1/me/avatar", user.token, pngPixels)
	s.putImage(204, "/v1/me/covers/1", user.token, jpegPixels)
	avatar, cover := s.avatarPath(), s.coverPath()

	s.Config.S3 = c
	s.tidy(new(objects.Tidier))
	equal(t, 2, stored.count())
	s.Expect(0, imagesInRows)
	s.expectImage(avatar, pngPixels)
	s.expectImage(cover, jpegPixels)
}

func TestWhileTheBucketIsDownNothingIsLostAndWhatWasHalfStoredGoesLater(t *testing.T) {
	stored, c := startBucket(t)
	s := start(t, func(all *config.Config) { all.S3 = c })
	user := s.user("ada")
	s.putImage(204, "/v1/me/avatar", user.token, pngPixels)
	before := s.avatarPath()

	stored.setDown(true)
	s.putImage(500, "/v1/me/avatar", user.token, jpegPixels)
	s.want(500, s.request(http.MethodGet, before, ""))
	sent := s.want(200, s.json(http.MethodPost, "/v1/scrobbles", user.token, object{"scrobbles": []object{
		{"artist": "A", "title": "T", "listened_at": 1_700_000_000, "cover": "/9j/LXBpeGVscw=="},
	}}))
	equal(t, 1, parse[struct {
		CoversRefused int64 `json:"covers_refused"`
	}](t, sent).CoversRefused)

	stored.setDown(false)
	equal(t, before, s.avatarPath())
	s.expectImage(before, pngPixels)
	s.Expect(2, unusedImages+" where delete_after > now()")
	s.Exec("update unused_objects set delete_after = now()")
	s.tidy(new(objects.Tidier))
	s.Expect(0, unusedImages)
	equal(t, 1, stored.count())
}

func TestAnAnimatedPictureIsServedAsItWasSent(t *testing.T) {
	s := start(t, nil)
	user := s.user("ada")
	const gif = "GIF89a-frames"
	// Such pictures are large.
	large := gif + strings.Repeat("x", 2_000_000-len(gif))
	s.putImage(204, "/v1/me/avatar", user.token, large)
	shown := s.request(http.MethodGet, s.avatarPath(), "")
	equal(t, "image/gif", shown.header("Content-Type"))
	equal(t, true, large == shown.body)
	s.putImage(204, "/v1/me/banner", user.token, gif)
	s.putImage(400, "/v1/me/avatar", user.token, "GIF")
	// Players show covers too, and not all of them know this type.
	playOnce(s, user, "Burial", "Archangel", "Untrue", 1_700_000_000)
	s.putImage(400, fmt.Sprintf("/v1/me/covers/%d", s.Count(trackNamed, "Archangel")), user.token, gif)
}
