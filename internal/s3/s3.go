// Package s3 makes the three calls we need to an S3-compatible bucket, signed with AWS Signature
// Version 4.
package s3

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/fmtracker/femme/internal/config"
	"github.com/fmtracker/femme/internal/upstream"
)

const (
	timeout = 15 * time.Second
	// maxAnswer is for answers that carry no object.
	maxAnswer = 64 * 1024
)

// Put stores an object.
func Put(ctx context.Context, client *http.Client, bucket *config.Bucket, name, contentType string, body []byte) error {
	_, err := send(ctx, client, bucket, http.MethodPut, name, contentType, body, maxAnswer)
	return err
}

// Get returns an object of at most maxBody bytes.
func Get(ctx context.Context, client *http.Client, bucket *config.Bucket, name string, maxBody int64) ([]byte, error) {
	return send(ctx, client, bucket, http.MethodGet, name, "", nil, maxBody)
}

// Delete deletes an object. Fine when there is no such object.
func Delete(ctx context.Context, client *http.Client, bucket *config.Bucket, name string) error {
	_, err := send(ctx, client, bucket, http.MethodDelete, name, "", nil, maxAnswer)
	if errors.Is(err, upstream.ErrNotFound) {
		return nil
	}
	return err
}

func send(ctx context.Context, client *http.Client, bucket *config.Bucket, method, name, contentType string, body []byte, maxBody int64) ([]byte, error) {
	url := bucket.Endpoint + "/" + bucket.Name + "/" + name
	digest, at := hexDigest(body), timestamp(time.Now())
	answer, err := upstream.Do(ctx, client, upstream.Call{
		Method:      method,
		URL:         url,
		Body:        body,
		ContentType: contentType,
		// A redirect would need another signature.
		NoRedirects:   true,
		Headers:       map[string]string{"x-amz-content-sha256": digest, "x-amz-date": at},
		Authorization: sign(bucket, method, url, digest, at),
		Timeout:       timeout,
		MaxBody:       maxBody,
	})
	return answer.Body, err
}

// sign returns the Authorization header. Names are lowercase letters, digits and slashes, so nothing
// in the path needs encoding.
func sign(bucket *config.Bucket, method, url, digest, at string) string {
	const signedHeaders = "host;x-amz-content-sha256;x-amz-date"
	_, rest, _ := strings.Cut(url, "://")
	host, path, _ := strings.Cut(rest, "/")
	request := fmt.Sprintf("%s\n/%s\n\nhost:%s\nx-amz-content-sha256:%s\nx-amz-date:%s\n\n%s\n%s",
		method, path, host, digest, at, signedHeaders, digest)
	day := at[:8]
	scope := day + "/" + bucket.Region + "/s3/aws4_request"
	text := "AWS4-HMAC-SHA256\n" + at + "\n" + scope + "\n" + hexDigest([]byte(request))

	key := []byte("AWS4" + bucket.SecretKey)
	for _, part := range []string{day, bucket.Region, "s3", "aws4_request", text} {
		mac := hmac.New(sha256.New, key)
		mac.Write([]byte(part))
		key = mac.Sum(nil)
	}
	return fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%x", bucket.AccessKey, scope, signedHeaders, key)
}

func hexDigest(data []byte) string {
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

// timestamp is such as 20130524T000000Z.
func timestamp(t time.Time) string { return t.UTC().Format("20060102T150405Z") }
