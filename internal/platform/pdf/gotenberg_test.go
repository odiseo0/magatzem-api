package pdf

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestGotenbergClientRenderHTMLMultipartAndAuth(t *testing.T) {
	var (
		mu          sync.Mutex
		gotPath     string
		gotAuth     string
		gotFields   = make(map[string]string)
		gotFiles    = make(map[string][]byte)
		samplePDF   = []byte("%PDF-1.7\n1 0 obj\n<<>>\nendobj\n%%EOF\n")
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		mr, err := r.MultipartReader()
		if err != nil {
			t.Fatalf("MultipartReader: %v", err)
		}
		for {
			part, err := mr.NextPart()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatalf("NextPart: %v", err)
			}
			data, _ := io.ReadAll(part)
			if part.FileName() != "" {
				gotFiles[part.FileName()] = data
			} else {
				gotFields[part.FormName()] = string(data)
			}
		}
		w.Header().Set("Content-Type", "application/pdf")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(samplePDF)
	}))
	t.Cleanup(srv.Close)

	client, err := NewGotenbergClient(GotenbergConfig{
		URL:               srv.URL,
		Timeout:           25 * time.Second,
		MaxConcurrency:    2,
		BasicAuthUser:     "got-user",
		BasicAuthPassword: "got-secret-password",
	})
	if err != nil {
		t.Fatalf("NewGotenbergClient: %v", err)
	}

	pdfBytes, err := client.RenderHTML(context.Background(), RenderHTMLRequest{
		IndexHTML:         []byte("<html><body><h1>Magatzem</h1><img src=\"img_1.webp\"></body></html>"),
		HeaderHTML:        []byte("<html><body><span style=\"font-size:9px\">Header</span></body></html>"),
		FooterHTML:        []byte("<html><body><span style=\"font-size:9px\" class=\"pageNumber\"></span></body></html>"),
		Assets:            map[string][]byte{"img_1.webp": []byte("RIFFmock")},
		MarginTop:         "15mm",
		MarginBottom:      "15mm",
		PrintBackground:   true,
		PreferCSSPageSize: true,
		Sync:              true,
	})
	if err != nil {
		t.Fatalf("RenderHTML: %v", err)
	}
	if !bytes.Equal(pdfBytes, samplePDF) {
		t.Fatalf("unexpected pdf bytes: %q", string(pdfBytes))
	}
	if gotPath != "/forms/chromium/convert/html" {
		t.Fatalf("path = %q, want /forms/chromium/convert/html", gotPath)
	}
	if gotAuth == "" {
		t.Fatal("expected Basic Auth header")
	}
	for _, wantFile := range []string{"index.html", "header.html", "footer.html", "img_1.webp"} {
		if _, ok := gotFiles[wantFile]; !ok {
			t.Fatalf("missing multipart file %q", wantFile)
		}
	}
	if gotFields["printBackground"] != "true" || gotFields["preferCssPageSize"] != "true" || gotFields["marginTop"] != "15mm" {
		t.Fatalf("unexpected multipart fields: %+v", gotFields)
	}
}

func TestGotenbergClientConcurrencyTimeoutAndValidation(t *testing.T) {
	var nilClient *GotenbergClient
	if _, err := nilClient.RenderHTML(context.Background(), RenderHTMLRequest{IndexHTML: []byte("<html></html>")}); !errors.Is(err, ErrPDFUnavailable) {
		t.Fatalf("nil client err = %v, want ErrPDFUnavailable", err)
	}

	if _, err := NewGotenbergClient(GotenbergConfig{URL: "http://user:pass@localhost:3000"}); err == nil {
		t.Fatal("expected error for embedded credentials in Gotenberg URL")
	}

	var inFlight atomic.Int32
	var maxObserved atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := inFlight.Add(1)
		for {
			prev := maxObserved.Load()
			if cur <= prev || maxObserved.CompareAndSwap(prev, cur) {
				break
			}
		}
		time.Sleep(60 * time.Millisecond)
		inFlight.Add(-1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("%PDF-1.7\n%%EOF\n"))
	}))
	t.Cleanup(srv.Close)

	client, err := NewGotenbergClient(GotenbergConfig{
		URL:            srv.URL,
		Timeout:        5 * time.Second,
		MaxConcurrency: 2,
	})
	if err != nil {
		t.Fatalf("NewGotenbergClient: %v", err)
	}

	// Reject asset path traversal.
	for _, badName := range []string{"../secret.txt", "sub/img.png", "index.html", ".hidden"} {
		_, err := client.RenderHTML(context.Background(), RenderHTMLRequest{
			IndexHTML: []byte("<html></html>"),
			Assets:    map[string][]byte{badName: []byte("x")},
		})
		if !errors.Is(err, ErrInvalidAssetName) {
			t.Fatalf("asset %q err = %v, want ErrInvalidAssetName", badName, err)
		}
	}

	// Semaphore bounds concurrent requests to 2.
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := client.RenderHTML(context.Background(), RenderHTMLRequest{
				IndexHTML: []byte("<html><body>ok</body></html>"),
			}); err != nil {
				t.Errorf("concurrent RenderHTML failed: %v", err)
			}
		}()
	}
	wg.Wait()
	if maxObserved.Load() > 2 {
		t.Fatalf("maxObserved concurrency = %d, want <= 2", maxObserved.Load())
	}

	// Sync timeout caps wait cleanly when server hangs.
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(500 * time.Millisecond):
		}
	}))
	t.Cleanup(slowSrv.Close)

	fastTimeoutClient, err := NewGotenbergClient(GotenbergConfig{
		URL:     slowSrv.URL,
		Timeout: 80 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewGotenbergClient slow: %v", err)
	}
	if _, err := fastTimeoutClient.RenderHTML(context.Background(), RenderHTMLRequest{
		IndexHTML: []byte("<html></html>"),
		Sync:      true,
	}); err == nil {
		t.Fatal("expected timeout error from slow Gotenberg server")
	}
}
