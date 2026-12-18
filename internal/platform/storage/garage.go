package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

var (
	// ErrObjectNotFound is returned by HeadObject or GetObject when the object does not exist in Garage S3.
	ErrObjectNotFound = errors.New("object not found in storage")
	// ErrObjectTooLarge is returned by GetObject when the object exceeds the caller's maxBytes limit.
	ErrObjectTooLarge = errors.New("object exceeds maximum allowed byte size")
)

// PresignedRequest holds a short-lived pre-signed S3 HTTP request.
type PresignedRequest struct {
	URL       string
	Method    string
	Headers   map[string]string
	ExpiresAt time.Time
}

// LogValue redacts signed URL query credentials and header values from slog output.
func (r PresignedRequest) LogValue() slog.Value {
	urlRedacted := ""
	if r.URL != "" {
		urlRedacted = "[REDACTED]"
	}
	return slog.GroupValue(
		slog.String("method", r.Method),
		slog.String("url", urlRedacted),
		slog.Int("headerCount", len(r.Headers)),
		slog.Time("expiresAt", r.ExpiresAt),
	)
}

// String prevents accidental secret leakage via fmt formatting.
func (r PresignedRequest) String() string {
	return fmt.Sprintf("PresignedRequest{Method:%q URL:[REDACTED] ExpiresAt:%s}", r.Method, r.ExpiresAt.Format(time.RFC3339))
}

// ObjectMetadata describes object headers returned by HeadObject, GetObject, or PutObject.
type ObjectMetadata struct {
	ContentLength int64
	ContentType   string
	ETag          string
}

// ObjectStore abstracts Garage S3 presigning, inspection, and streaming object operations.
type ObjectStore interface {
	PresignPutObject(ctx context.Context, bucket, key, contentType string, ttl time.Duration) (PresignedRequest, error)
	PresignGetObject(ctx context.Context, bucket, key string, ttl time.Duration) (PresignedRequest, error)
	HeadObject(ctx context.Context, bucket, key string) (ObjectMetadata, error)
	GetObject(ctx context.Context, bucket, key string, maxBytes int64) (io.ReadCloser, ObjectMetadata, error)
	PutObject(ctx context.Context, bucket, key, contentType string, body io.Reader, contentLength int64) (ObjectMetadata, error)
	DeleteObject(ctx context.Context, bucket, key string) error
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

// LogValue redacts Garage S3 static credentials from slog output.
func (c GarageConfig) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("endpoint", c.Endpoint),
		slog.String("region", c.Region),
		slog.Bool("usePathStyle", c.UsePathStyle),
		slog.Bool("credentialsSet", c.AccessKeyID != "" || c.SecretAccessKey != ""),
	)
}

// String prevents accidental credential leakage via fmt formatting.
func (c GarageConfig) String() string {
	return fmt.Sprintf("GarageConfig{Endpoint:%q Region:%q UsePathStyle:%t CredentialsSet:%t}", c.Endpoint, c.Region, c.UsePathStyle, c.AccessKeyID != "" || c.SecretAccessKey != "")
}

// GarageClient wraps aws-sdk-go-v2/service/s3 configured for Garage S3 path-style SigV4 compatibility.
// Source: https://pkg.go.dev/github.com/aws/aws-sdk-go-v2/service/s3#NewPresignClient
// Source: https://garagehq.deuxfleurs.fr/documentation/connect/apps/
type GarageClient struct {
	client       *s3.Client
	streamClient *s3.Client
	presigner    *s3.PresignClient
	now          func() time.Time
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

	// Streaming transfers (up to 25 MiB) are governed by the caller's context.Context deadline
	// rather than a fixed 10s client timeout.
	streamHTTPClient := cfg.HTTPClient
	if streamHTTPClient == nil {
		var transport http.RoundTripper
		if dt, ok := http.DefaultTransport.(*http.Transport); ok {
			cloned := dt.Clone()
			cloned.ResponseHeaderTimeout = 15 * time.Second
			transport = cloned
		}
		streamHTTPClient = &http.Client{
			Timeout:   0,
			Transport: transport,
		}
	}

	newS3Client := func(hc *http.Client) *s3.Client {
		awsCfg := aws.Config{
			Region:      region,
			Credentials: credentials.NewStaticCredentialsProvider(cfg.AccessKeyID, cfg.SecretAccessKey, ""),
			HTTPClient:  hc,
		}
		// Configure UsePathStyle and disable automatic flexible checksum headers/trailers
		// for Garage S3 SigV4 compatibility.
		// Source: https://pkg.go.dev/github.com/aws/aws-sdk-go-v2/service/s3#Options
		return s3.NewFromConfig(awsCfg, func(o *s3.Options) {
			o.BaseEndpoint = aws.String(endpoint)
			o.UsePathStyle = cfg.UsePathStyle
			o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
			o.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
		})
	}

	s3Client := newS3Client(httpClient)
	streamS3Client := newS3Client(streamHTTPClient)

	return &GarageClient{
		client:       s3Client,
		streamClient: streamS3Client,
		presigner:    s3.NewPresignClient(s3Client),
		now:          func() time.Time { return time.Now().UTC() },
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

// GetObject streams an object from Garage S3 bounded strictly to maxBytes.
// Source: https://pkg.go.dev/github.com/aws/aws-sdk-go-v2/service/s3#Client.GetObject
func (g *GarageClient) GetObject(ctx context.Context, bucket, key string, maxBytes int64) (io.ReadCloser, ObjectMetadata, error) {
	if g == nil || g.streamClient == nil {
		return nil, ObjectMetadata{}, errors.New("garage client is not initialized")
	}
	if strings.TrimSpace(bucket) == "" || strings.TrimSpace(key) == "" {
		return nil, ObjectMetadata{}, errors.New("bucket and key are required")
	}
	if maxBytes <= 0 {
		return nil, ObjectMetadata{}, errors.New("maxBytes must be positive")
	}

	out, err := g.streamClient.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		if isS3NotFound(err) {
			return nil, ObjectMetadata{}, ErrObjectNotFound
		}
		return nil, ObjectMetadata{}, fmt.Errorf("get object failed (bucket=%s key=%s): %s", bucket, key, safeS3ErrorSummary(err))
	}

	var length int64
	if out.ContentLength != nil {
		length = *out.ContentLength
		if length > maxBytes {
			_ = out.Body.Close()
			return nil, ObjectMetadata{}, ErrObjectTooLarge
		}
	}

	meta := ObjectMetadata{
		ContentLength: length,
		ContentType:   aws.ToString(out.ContentType),
		ETag:          aws.ToString(out.ETag),
	}
	return &boundedReadCloser{
		rc:        out.Body,
		lr:        io.LimitReader(out.Body, maxBytes+1),
		remaining: maxBytes,
	}, meta, nil
}

// PutObject uploads a server-generated object to Garage S3 using the streaming client.
// Source: https://pkg.go.dev/github.com/aws/aws-sdk-go-v2/service/s3#Client.PutObject
func (g *GarageClient) PutObject(
	ctx context.Context,
	bucket, key, contentType string,
	body io.Reader,
	contentLength int64,
) (ObjectMetadata, error) {
	if g == nil || g.streamClient == nil {
		return ObjectMetadata{}, errors.New("garage client is not initialized")
	}
	if strings.TrimSpace(bucket) == "" || strings.TrimSpace(key) == "" {
		return ObjectMetadata{}, errors.New("bucket and key are required")
	}
	if body == nil {
		return ObjectMetadata{}, errors.New("object body is required")
	}
	if contentLength < 0 {
		return ObjectMetadata{}, errors.New("contentLength must be >= 0")
	}

	input := &s3.PutObjectInput{
		Bucket:        aws.String(bucket),
		Key:           aws.String(key),
		Body:          body,
		ContentLength: aws.Int64(contentLength),
	}
	if strings.TrimSpace(contentType) != "" {
		input.ContentType = aws.String(contentType)
	}

	var opts []func(*s3.Options)
	if _, seekable := body.(io.Seeker); !seekable {
		// Allow streaming unseekable io.Reader over HTTP/HTTPS without failing SigV4 payload hashing.
		opts = append(opts, s3.WithAPIOptions(v4.SwapComputePayloadSHA256ForUnsignedPayloadMiddleware))
	}

	out, err := g.streamClient.PutObject(ctx, input, opts...)
	if err != nil {
		return ObjectMetadata{}, fmt.Errorf("put object failed (bucket=%s key=%s): %s", bucket, key, safeS3ErrorSummary(err))
	}

	return ObjectMetadata{
		ContentLength: contentLength,
		ContentType:   contentType,
		ETag:          aws.ToString(out.ETag),
	}, nil
}

// DeleteObject removes an object from Garage S3 (idempotent when already absent).
// Source: https://pkg.go.dev/github.com/aws/aws-sdk-go-v2/service/s3#Client.DeleteObject
func (g *GarageClient) DeleteObject(ctx context.Context, bucket, key string) error {
	if g == nil || g.streamClient == nil {
		return errors.New("garage client is not initialized")
	}
	if strings.TrimSpace(bucket) == "" || strings.TrimSpace(key) == "" {
		return errors.New("bucket and key are required")
	}

	_, err := g.streamClient.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		if isS3NotFound(err) {
			return nil
		}
		return fmt.Errorf("delete object failed (bucket=%s key=%s): %s", bucket, key, safeS3ErrorSummary(err))
	}
	return nil
}

type boundedReadCloser struct {
	rc        io.ReadCloser
	lr        io.Reader
	remaining int64
}

func (b *boundedReadCloser) Read(p []byte) (int, error) {
	n, err := b.lr.Read(p)
	if int64(n) > b.remaining {
		return int(b.remaining), ErrObjectTooLarge
	}
	b.remaining -= int64(n)
	return n, err
}

func (b *boundedReadCloser) Close() error {
	return b.rc.Close()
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
