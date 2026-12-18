package storage

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

// ErrObjectNotFound is returned by HeadObject when the object does not exist in Garage S3.
var ErrObjectNotFound = errors.New("object not found in storage")

// PresignedRequest holds a short-lived pre-signed S3 HTTP request.
type PresignedRequest struct {
	URL       string
	Method    string
	Headers   map[string]string
	ExpiresAt time.Time
}

// ObjectMetadata describes object headers returned by HeadObject.
type ObjectMetadata struct {
	ContentLength int64
	ContentType   string
	ETag          string
}

// ObjectStore abstracts Garage S3 presigning and object verification for media services.
type ObjectStore interface {
	PresignPutObject(ctx context.Context, bucket, key, contentType string, ttl time.Duration) (PresignedRequest, error)
	PresignGetObject(ctx context.Context, bucket, key string, ttl time.Duration) (PresignedRequest, error)
	HeadObject(ctx context.Context, bucket, key string) (ObjectMetadata, error)
}

// GarageConfig configures a GarageClient.
type GarageConfig struct {
	Endpoint        string
	Region          string
	AccessKeyID     string
	SecretAccessKey string
	UsePathStyle    bool
	HTTPClient      *http.Client
}

// GarageClient wraps aws-sdk-go-v2/service/s3 configured for Garage S3 path-style SigV4 compatibility.
// Source: https://pkg.go.dev/github.com/aws/aws-sdk-go-v2/service/s3#NewPresignClient
// Source: https://garagehq.deuxfleurs.fr/documentation/connect/apps/
type GarageClient struct {
	client    *s3.Client
	presigner *s3.PresignClient
	now       func() time.Time
}

// NewGarageClient creates a Garage S3 ObjectStore client with static credentials and path-style addressing.
func NewGarageClient(cfg GarageConfig) (*GarageClient, error) {
	endpoint := strings.TrimRight(strings.TrimSpace(cfg.Endpoint), "/")
	if endpoint == "" {
		return nil, errors.New("garage endpoint is required")
	}
	region := strings.TrimSpace(cfg.Region)
	if region == "" {
		region = "garage"
	}
	if strings.TrimSpace(cfg.AccessKeyID) == "" || strings.TrimSpace(cfg.SecretAccessKey) == "" {
		return nil, errors.New("garage credentials are required")
	}

	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Second}
	}

	awsCfg := aws.Config{
		Region:      region,
		Credentials: credentials.NewStaticCredentialsProvider(cfg.AccessKeyID, cfg.SecretAccessKey, ""),
		HTTPClient:  httpClient,
	}

	// Configure UsePathStyle and disable automatic flexible checksum headers/trailers
	// for Garage S3 SigV4 compatibility.
	// Source: https://pkg.go.dev/github.com/aws/aws-sdk-go-v2/service/s3#Options
	s3Client := s3.NewFromConfig(awsCfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(endpoint)
		o.UsePathStyle = cfg.UsePathStyle
		o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
		o.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
	})

	return &GarageClient{
		client:    s3Client,
		presigner: s3.NewPresignClient(s3Client),
		now:       func() time.Time { return time.Now().UTC() },
	}, nil
}

// WithClock overrides the clock used to compute ExpiresAt (intended for tests).
func (g *GarageClient) WithClock(fn func() time.Time) {
	if fn != nil {
		g.now = fn
	}
}

// PresignPutObject generates a SigV4 presigned PUT URL and required Content-Type header.
func (g *GarageClient) PresignPutObject(
	ctx context.Context,
	bucket, key, contentType string,
	ttl time.Duration,
) (PresignedRequest, error) {
	if g == nil || g.presigner == nil {
		return PresignedRequest{}, errors.New("garage client is not initialized")
	}
	if strings.TrimSpace(bucket) == "" || strings.TrimSpace(key) == "" {
		return PresignedRequest{}, errors.New("bucket and key are required")
	}
	if ttl <= 0 {
		ttl = 15 * time.Minute
	}

	now := g.now().UTC()
	input := &s3.PutObjectInput{
		Bucket: aws.String(bucket),
		Key:    aws.String(key),
	}
	if strings.TrimSpace(contentType) != "" {
		input.ContentType = aws.String(contentType)
	}

	res, err := g.presigner.PresignPutObject(ctx, input, s3.WithPresignExpires(ttl))
	if err != nil {
		return PresignedRequest{}, fmt.Errorf("presign put object: %w", err)
	}

	headers := flattenSignedHeaders(res.SignedHeader)
	if _, ok := headers["Content-Type"]; !ok && strings.TrimSpace(contentType) != "" {
		headers["Content-Type"] = contentType
	}

	return PresignedRequest{
		URL:       res.URL,
		Method:    res.Method,
		Headers:   headers,
		ExpiresAt: now.Add(ttl),
	}, nil
}

// PresignGetObject generates a SigV4 presigned GET URL for downloading or caching an object.
func (g *GarageClient) PresignGetObject(
	ctx context.Context,
	bucket, key string,
	ttl time.Duration,
) (PresignedRequest, error) {
	if g == nil || g.presigner == nil {
		return PresignedRequest{}, errors.New("garage client is not initialized")
	}
	if strings.TrimSpace(bucket) == "" || strings.TrimSpace(key) == "" {
		return PresignedRequest{}, errors.New("bucket and key are required")
	}
	if ttl <= 0 {
		ttl = 15 * time.Minute
	}

	now := g.now().UTC()
	res, err := g.presigner.PresignGetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(bucket),
		Key:    aws.String(key),
	}, s3.WithPresignExpires(ttl))
	if err != nil {
		return PresignedRequest{}, fmt.Errorf("presign get object: %w", err)
	}

	return PresignedRequest{
		URL:       res.URL,
		Method:    res.Method,
		Headers:   flattenSignedHeaders(res.SignedHeader),
		ExpiresAt: now.Add(ttl),
	}, nil
}

// HeadObject inspects object existence, byte length, and MIME content type in Garage S3.
func (g *GarageClient) HeadObject(ctx context.Context, bucket, key string) (ObjectMetadata, error) {
	if g == nil || g.client == nil {
		return ObjectMetadata{}, errors.New("garage client is not initialized")
	}
	if strings.TrimSpace(bucket) == "" || strings.TrimSpace(key) == "" {
		return ObjectMetadata{}, errors.New("bucket and key are required")
	}

	out, err := g.client.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		if isS3NotFound(err) {
			return ObjectMetadata{}, ErrObjectNotFound
		}
		return ObjectMetadata{}, fmt.Errorf("head object failed (bucket=%s key=%s): %s", bucket, key, safeS3ErrorSummary(err))
	}

	var length int64
	if out.ContentLength != nil {
		length = *out.ContentLength
	}
	return ObjectMetadata{
		ContentLength: length,
		ContentType:   aws.ToString(out.ContentType),
		ETag:          aws.ToString(out.ETag),
	}, nil
}

func flattenSignedHeaders(h http.Header) map[string]string {
	out := make(map[string]string)
	for k, vals := range h {
		if strings.EqualFold(k, "Host") || len(vals) == 0 {
			continue
		}
		out[k] = vals[0]
	}
	return out
}

func isS3NotFound(err error) bool {
	var notFound *types.NotFound
	if errors.As(err, &notFound) {
		return true
	}
	var noSuchKey *types.NoSuchKey
	if errors.As(err, &noSuchKey) {
		return true
	}
	var respErr *awshttp.ResponseError
	if errors.As(err, &respErr) && respErr.HTTPStatusCode() == http.StatusNotFound {
		return true
	}
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		code := apiErr.ErrorCode()
		return code == "NotFound" || code == "NoSuchKey" || code == "404"
	}
	return false
}

func safeS3ErrorSummary(err error) string {
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		return fmt.Sprintf("s3 api error %s", apiErr.ErrorCode())
	}
	var respErr *awshttp.ResponseError
	if errors.As(err, &respErr) {
		return fmt.Sprintf("s3 http status %d", respErr.HTTPStatusCode())
	}
	return "s3 request failed"
}
