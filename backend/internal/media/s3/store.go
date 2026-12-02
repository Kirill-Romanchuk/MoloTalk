// Package s3 implements Media's private object store and browser URL signer.
package s3

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"

	"github.com/MoloTeam/MoloTalk/backend/internal/media"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/clock"
)

const region = "us-east-1"

type Store struct {
	client   *awss3.Client
	origin   url.URL
	bucket   string
	identity aws.Credentials
	clock    clock.Clock
	signer   *v4.Signer
}

func New(endpoint, origin, bucket, key, secret string, clk clock.Clock) (*Store, error) {
	browser, err := url.Parse(origin)
	if !validEndpoint(browser, err) || browser.Scheme != "https" {
		return nil, errors.New("media: invalid browser S3 origin")
	}
	private, err := url.Parse(endpoint)
	if !validEndpoint(private, err) || private.Scheme != "http" && private.Scheme != "https" ||
		bucket == "" || strings.ContainsAny(bucket, "/\\") || key == "" || secret == "" {
		return nil, errors.New("media: invalid private S3 configuration")
	}
	client := awss3.New(awss3.Options{
		Region: region, BaseEndpoint: aws.String(endpoint), UsePathStyle: true,
		Credentials:                credentials.NewStaticCredentialsProvider(key, secret, ""),
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
	})
	return &Store{
		client: client, origin: *browser, bucket: bucket, clock: clk, signer: v4.NewSigner(),
		identity: aws.Credentials{AccessKeyID: key, SecretAccessKey: secret},
	}, nil
}

func validEndpoint(u *url.URL, err error) bool {
	return err == nil && u != nil && u.Hostname() != "" && u.User == nil && !u.ForceQuery &&
		u.RawQuery == "" && u.Fragment == "" && (u.Path == "" || u.Path == "/")
}

func (s *Store) Check(ctx context.Context) error {
	// List only the allowed prefix so health checks use the same permissions as reconciliation.
	for _, prefix := range []string{media.CandidatePrefix, media.MessageCandidatePrefix} {
		_, err := s.client.ListObjectsV2(ctx, &awss3.ListObjectsV2Input{
			Bucket: &s.bucket, Prefix: aws.String(prefix), MaxKeys: aws.Int32(1),
		})
		if err != nil {
			return objectError(err)
		}
	}
	return nil
}

func (s *Store) Sign(ctx context.Context, method, key, header string, ttl time.Duration) (string, error) {
	if ttl <= 0 {
		return "", media.ErrState
	}
	target := s.origin
	target.Path = "/" + s.bucket + "/" + key
	query := target.Query()
	query.Set("X-Amz-Expires", strconv.FormatInt(int64((ttl+time.Second-1)/time.Second), 10))
	if method == http.MethodGet && header != "" {
		query.Set("response-content-disposition", header)
	}
	target.RawQuery = query.Encode()
	request, err := http.NewRequestWithContext(ctx, method, target.String(), nil)
	if err != nil {
		return "", media.ErrUnavailable
	}
	if method == http.MethodPut && header != "" {
		request.Header.Set("Content-Type", header)
	}
	signed, _, err := s.signer.PresignHTTP(ctx, s.identity, request, "UNSIGNED-PAYLOAD", "s3", region, s.clock.Now(),
		func(options *v4.SignerOptions) { options.DisableURIPathEscaping = true })
	if err != nil {
		return "", media.ErrUnavailable
	}
	return signed, nil
}

func (s *Store) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	object, err := s.client.GetObject(ctx, &awss3.GetObjectInput{Bucket: &s.bucket, Key: &key})
	if err != nil {
		return nil, objectError(err)
	}
	return object.Body, nil
}

func (s *Store) Write(ctx context.Context, key, contentType string, data []byte) error {
	_, err := s.client.PutObject(ctx, &awss3.PutObjectInput{
		Bucket: &s.bucket, Key: &key, Body: bytes.NewReader(data), ContentType: &contentType,
		ContentDisposition: aws.String("inline"), ContentLength: aws.Int64(int64(len(data))),
		CacheControl: aws.String("private, no-store"),
	})
	return objectError(err)
}

func (s *Store) Delete(ctx context.Context, key string) error {
	_, err := s.client.DeleteObject(ctx, &awss3.DeleteObjectInput{Bucket: &s.bucket, Key: &key})
	err = objectError(err)
	if errors.Is(err, media.ErrObjectAbsent) {
		return nil
	}
	return err
}

func (s *Store) WalkCandidates(ctx context.Context, before time.Time, visit func(string) error) error {
	for _, prefix := range []string{media.CandidatePrefix, media.MessageCandidatePrefix} {
		if err := s.walkPrefix(ctx, prefix, before, visit); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) walkPrefix(ctx context.Context, prefix string, before time.Time, visit func(string) error) error {
	pages := awss3.NewListObjectsV2Paginator(s.client, &awss3.ListObjectsV2Input{
		Bucket: &s.bucket, Prefix: aws.String(prefix),
	})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return objectError(err)
		}
		for _, object := range page.Contents {
			if object.Key != nil && object.LastModified != nil && object.LastModified.Before(before) {
				if err := visit(*object.Key); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func objectError(err error) error {
	if err == nil {
		return nil
	}
	var response smithy.APIError
	if errors.As(err, &response) && (response.ErrorCode() == "NoSuchKey" || response.ErrorCode() == "NotFound") {
		return media.ErrObjectAbsent
	}
	return media.ErrUnavailable
}
