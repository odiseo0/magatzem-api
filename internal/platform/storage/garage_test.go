package storage

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type mockObject struct {
	body        []byte
	contentType string
}

func newMockS3Server(t *testing.T) (*httptest.Server, *sync.Map) {
	t.Helper()
	objects := &sync.Map{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/")
		switch r.Method {
		case http.MethodPut:
			body, err := io.ReadAll(r.Body)
			if err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			objects.Store(path, mockObject{
				body:        body,
				contentType: r.Header.Get("Content-Type"),
			})
			w.Header().Set("ETag", `"mock-etag-1"`)
			w.WriteHeader(http.StatusOK)
		case http.MethodHead:
			val, ok := objects.Load(path)
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			obj := val.(mockObject)
			w.Header().Set("Content-Type", obj.contentType)
			w.Header().Set("Content-Length", strconv.Itoa(len(obj.body)))
			w.Header().Set("ETag", `"mock-etag-1"`)
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			val, ok := objects.Load(path)
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			obj := val.(mockObject)
			w.Header().Set("Content-Type", obj.contentType)
			w.Header().Set("Content-Length", strconv.Itoa(len(obj.body)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(obj.body)
		case http.MethodDelete:
			if _, loaded := objects.LoadAndDelete(path); !loaded {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, objects
}

func TestGarageClientPresignAndHeadAgainstMockS3(t *testing.T) {
	srv, _ := newMockS3Server(t)

	const accessKey = "GK_TEST_ACCESS_KEY_SECRET"
	const secretKey = "SUPER_SECRET_GARAGE_KEY_DO_NOT_LEAK"

	client, err := NewGarageClient(GarageConfig{
		Endpoint:        srv.URL,
		Region:          "garage",
		AccessKeyID:     accessKey,
		SecretAccessKey: secretKey,
		UsePathStyle:    true,
	})
	if err != nil {
		t.Fatalf("NewGarageClient: %v", err)
	}
	fixedNow := time.Date(2026, 12, 18, 8, 0, 0, 0, time.UTC)
	client.WithClock(func() time.Time { return fixedNow })

	ctx := context.Background()
	const bucket = "magatzem-media"
	const key = "workspaces/019b2b00-1111-7000-8000-000000000001/item_photo/2026/12/019b2b00-2222-7000-8000-000000000002.webp"

	// 1. Missing object maps cleanly to ErrObjectNotFound.
	if _, err := client.HeadObject(ctx, bucket, key); !errors.Is(err, ErrObjectNotFound) {
		t.Fatalf("HeadObject missing err = %v, want ErrObjectNotFound", err)
	}

	// 2. PresignPutObject creates a path-style SigV4 URL without flexible checksum query params.
	putReq, err := client.PresignPutObject(ctx, bucket, key, "image/webp", 10*time.Minute)
	if err != nil {
		t.Fatalf("PresignPutObject: %v", err)
	}
	if putReq.Method != http.MethodPut {
		t.Fatalf("Method = %q, want PUT", putReq.Method)
	}
	if !putReq.ExpiresAt.Equal(fixedNow.Add(10 * time.Minute)) {
		t.Fatalf("ExpiresAt = %v, want %v", putReq.ExpiresAt, fixedNow.Add(10*time.Minute))
	}
	parsedPut, err := url.Parse(putReq.URL)
	if err != nil {
		t.Fatalf("parse put URL: %v", err)
	}
	if parsedPut.Path != "/"+bucket+"/"+key {
		t.Fatalf("expected path-style URL /%s/%s, got %q", bucket, key, parsedPut.Path)
	}
	if parsedPut.Query().Get("X-Amz-Algorithm") != "AWS4-HMAC-SHA256" {
		t.Fatalf("expected SigV4 X-Amz-Algorithm, got %q", parsedPut.Query().Get("X-Amz-Algorithm"))
	}
	for param := range parsedPut.Query() {
		if strings.HasPrefix(strings.ToLower(param), "x-amz-checksum-") || strings.EqualFold(param, "x-amz-sdk-checksum-algorithm") {
			t.Fatalf("unexpected checksum query parameter %q in presigned URL", param)
		}
	}
	if strings.Contains(putReq.URL, secretKey) {
		t.Fatal("presigned URL leaked secretKey")
	}

	// 3. Upload via presigned PUT URL with required headers against mock S3.
	payload := []byte("fake-webp-bytes-12345")
	httpReq, err := http.NewRequestWithContext(ctx, putReq.Method, putReq.URL, strings.NewReader(string(payload)))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	for k, v := range putReq.Headers {
		httpReq.Header.Set(k, v)
	}
	putResp, err := http.DefaultClient.Do(httpReq)
	if err != nil {
		t.Fatalf("PUT presigned URL: %v", err)
	}
	_ = putResp.Body.Close()
	if putResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT status = %d, want 200", putResp.StatusCode)
	}

	// 4. HeadObject returns exact byte size and content type.
	meta, err := client.HeadObject(ctx, bucket, key)
	if err != nil {
		t.Fatalf("HeadObject after PUT: %v", err)
	}
	if meta.ContentLength != int64(len(payload)) || meta.ContentType != "image/webp" {
		t.Fatalf("unexpected HeadObject meta: %+v", meta)
	}

	// 5. PresignGetObject downloads uploaded object via path-style URL.
	getReq, err := client.PresignGetObject(ctx, bucket, key, 5*time.Minute)
	if err != nil {
		t.Fatalf("PresignGetObject: %v", err)
	}
	parsedGet, err := url.Parse(getReq.URL)
	if err != nil {
		t.Fatalf("parse get URL: %v", err)
	}
	if parsedGet.Path != "/"+bucket+"/"+key {
		t.Fatalf("expected GET path-style URL, got %q", parsedGet.Path)
	}
	getResp, err := http.Get(getReq.URL)
	if err != nil {
		t.Fatalf("GET presigned URL: %v", err)
	}
	gotBody, _ := io.ReadAll(getResp.Body)
	_ = getResp.Body.Close()
	if getResp.StatusCode != http.StatusOK || string(gotBody) != string(payload) {
		t.Fatalf("GET status=%d body=%q, want 200 %q", getResp.StatusCode, string(gotBody), string(payload))
	}
}

func TestGarageClientErrorRedactsCredentials(t *testing.T) {
	const secretKey = "VERY_SECRET_GARAGE_KEY_987"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)

	client, err := NewGarageClient(GarageConfig{
		Endpoint:        srv.URL,
		Region:          "garage",
		AccessKeyID:     "GK_ACCESS_987",
		SecretAccessKey: secretKey,
		UsePathStyle:    true,
	})
	if err != nil {
		t.Fatalf("NewGarageClient: %v", err)
	}

	_, err = client.HeadObject(context.Background(), "bkt", "key")
	if err == nil {
		t.Fatal("expected error from 500 response")
	}
	if strings.Contains(err.Error(), secretKey) || strings.Contains(err.Error(), "GK_ACCESS_987") {
		t.Fatalf("error leaked Garage credentials: %v", err)
	}
	if _, err := client.PutObject(context.Background(), "bkt", "key", "text/csv", bytes.NewReader([]byte("a,b")), 3); err == nil {
		t.Fatal("expected PutObject error from 500 response")
	} else if strings.Contains(err.Error(), secretKey) || strings.Contains(err.Error(), "GK_ACCESS_987") {
		t.Fatalf("PutObject error leaked Garage credentials: %v", err)
	}
	if _, _, err := client.GetObject(context.Background(), "bkt", "key", 1024); err == nil {
		t.Fatal("expected GetObject error from 500 response")
	} else if strings.Contains(err.Error(), secretKey) || strings.Contains(err.Error(), "GK_ACCESS_987") {
		t.Fatalf("GetObject error leaked Garage credentials: %v", err)
	}
	if err := client.DeleteObject(context.Background(), "bkt", "key"); err == nil {
		t.Fatal("expected DeleteObject error from 500 response")
	} else if strings.Contains(err.Error(), secretKey) || strings.Contains(err.Error(), "GK_ACCESS_987") {
		t.Fatalf("DeleteObject error leaked Garage credentials: %v", err)
	}
}

func TestGarageClientStreamingPutGetDeleteAndBounds(t *testing.T) {
	srv, objects := newMockS3Server(t)

	client, err := NewGarageClient(GarageConfig{
		Endpoint:        srv.URL,
		Region:          "garage",
		AccessKeyID:     "GK_STREAM_ACCESS",
		SecretAccessKey: "GK_STREAM_SECRET",
		UsePathStyle:    true,
	})
	if err != nil {
		t.Fatalf("NewGarageClient: %v", err)
	}

	ctx := context.Background()
	const bucket = "magatzem-media"
	const key = "workspaces/019b2b00-1111-7000-8000-000000000001/export_report/2026/12/019b2b00-3333-7000-8000-000000000003.csv"

	// 1. PutObject works with both seekable and unseekable io.Reader.
	payload := []byte("sku;name\nSKU-1;Guantes\n")
	meta, err := client.PutObject(ctx, bucket, key, "text/csv; charset=utf-8", io.NopCloser(bytes.NewReader(payload)), int64(len(payload)))
	if err != nil {
		t.Fatalf("PutObject unseekable: %v", err)
	}
	if meta.ContentLength != int64(len(payload)) {
		t.Fatalf("PutObject ContentLength = %d, want %d", meta.ContentLength, len(payload))
	}

	// 2. GetObject streams exact bytes within maxBytes.
	rc, gotMeta, err := client.GetObject(ctx, bucket, key, 1024)
	if err != nil {
		t.Fatalf("GetObject: %v", err)
	}
	got, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		t.Fatalf("ReadAll GetObject: %v", err)
	}
	if !bytes.Equal(got, payload) || gotMeta.ContentLength != int64(len(payload)) {
		t.Fatalf("GetObject got=%q meta=%+v, want %q", string(got), gotMeta, string(payload))
	}

	// 3. GetObject enforces maxBytes cap cleanly.
	if rc2, _, err := client.GetObject(ctx, bucket, key, 5); !errors.Is(err, ErrObjectTooLarge) {
		if rc2 != nil {
			_ = rc2.Close()
		}
		t.Fatalf("GetObject maxBytes=5 err = %v, want ErrObjectTooLarge", err)
	}

	// 4. DeleteObject removes object and is idempotent on missing object.
	if err := client.DeleteObject(ctx, bucket, key); err != nil {
		t.Fatalf("DeleteObject: %v", err)
	}
	if _, ok := objects.Load(bucket + "/" + key); ok {
		t.Fatal("expected object deleted from mock S3")
	}
	if err := client.DeleteObject(ctx, bucket, key); err != nil {
		t.Fatalf("idempotent DeleteObject on missing object failed: %v", err)
	}
	if _, _, err := client.GetObject(ctx, bucket, key, 1024); !errors.Is(err, ErrObjectNotFound) {
		t.Fatalf("GetObject after DeleteObject err = %v, want ErrObjectNotFound", err)
	}
}
