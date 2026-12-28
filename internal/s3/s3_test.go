package s3

import (
	"testing"
	"time"

	"github.com/fmtracker/femme/internal/config"
)

func TestSignatureIsWhatAnotherImplementationMakesOfTheSameRequest(t *testing.T) {
	at := timestamp(time.Unix(1_369_353_600, 0))
	if at != "20130524T000000Z" {
		t.Fatalf("timestamp is %s", at)
	}
	bucket := &config.Bucket{Endpoint: "http://127.0.0.1:3900", Name: "femme", Region: "garage", AccessKey: "id", SecretKey: "secret"}
	want := "AWS4-HMAC-SHA256 Credential=id/20130524/garage/s3/aws4_request, SignedHeaders=host;x-amz-content-sha256;x-amz-date, Signature=2094e684483875f98f1723b377b6b0d4fcb941ee1f1676a3ba775167ce496b7d"
	if got := sign(bucket, "PUT", "http://127.0.0.1:3900/femme/covers/0123", hexDigest([]byte("hello")), at); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}
