package pdf

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	// MaxSyncTimeout caps synchronous Gotenberg renders below HTTP_WRITE_TIMEOUT (30s).
	MaxSyncTimeout = 20 * time.Second
	// MaxResponsePDFBytes bounds generated PDFs returned by Gotenberg (25 MiB).
	MaxResponsePDFBytes int64 = 25 * 1024 * 1024
)

var (
	// ErrPDFUnavailable is returned when Gotenberg is not configured or unreachable as configured.
	ErrPDFUnavailable = errors.New("pdf rendering service is unavailable")
	// ErrInvalidAssetName is returned when a local multipart asset filename fails path-traversal checks.
	ErrInvalidAssetName = errors.New("invalid local pdf asset filename")

	safeAssetNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

// PDFRenderer renders HTML templates and local assets into PDF bytes.
type PDFRenderer interface {
	RenderHTML(ctx context.Context, req RenderHTMLRequest) ([]byte, error)
}

// RenderHTMLRequest specifies the HTML parts, local assets, and Chromium print settings.
// Source: https://gotenberg.dev/docs/routes#html-file-into-pdf-route
type RenderHTMLRequest struct {
	IndexHTML         []byte
	HeaderHTML        []byte
	FooterHTML        []byte
	Assets            map[string][]byte
	MarginTop         string
	MarginBottom      string
	MarginLeft        string
	MarginRight       string
	PaperWidth        string
	PaperHeight       string
	Landscape         bool
	PreferCSSPageSize bool
	PrintBackground   bool
	Sync              bool
}

// GotenbergConfig configures GotenbergClient.
type GotenbergConfig struct {
	URL               string
	Timeout           time.Duration
	MaxConcurrency    int
	BasicAuthUser     string
	BasicAuthPassword string
	HTTPClient        *http.Client
}

// LogValue redacts Gotenberg Basic Auth credentials from slog output.
func (c GotenbergConfig) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("url", c.URL),
		slog.Duration("timeout", c.Timeout),
		slog.Int("maxConcurrency", c.MaxConcurrency),
		slog.Bool("basicAuthSet", c.BasicAuthUser != "" || c.BasicAuthPassword != ""),
	)
}

// String prevents accidental credential leakage via fmt formatting.
func (c GotenbergConfig) String() string {
	return fmt.Sprintf("GotenbergConfig{URL:%q Timeout:%s MaxConcurrency:%d BasicAuthSet:%t}", c.URL, c.Timeout, c.MaxConcurrency, c.BasicAuthUser != "" || c.BasicAuthPassword != "")
}

// GotenbergClient renders PDFs via Gotenberg v8's Chromium HTML-to-PDF endpoint.
type GotenbergClient struct {
	endpoint   string
	timeout    time.Duration
	sem        chan struct{}
	basicUser  string
	basicPass  string
	httpClient *http.Client
}

// NewGotenbergClient constructs a bounded Gotenberg v8 client.
func NewGotenbergClient(cfg GotenbergConfig) (*GotenbergClient, error) {
	rawURL := strings.TrimRight(strings.TrimSpace(cfg.URL), "/")
	if rawURL == "" {
		return nil, errors.New("gotenberg URL is required")
	}
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("gotenberg URL must be a valid http or https URL")
	}
	if u.User != nil {
		return nil, errors.New("gotenberg URL must not contain embedded credentials")
	}
	if (cfg.BasicAuthUser == "") != (cfg.BasicAuthPassword == "") {
		return nil, errors.New("gotenberg basic auth user and password must both be set")
	}

	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = MaxSyncTimeout
	}
	maxConc := cfg.MaxConcurrency
	if maxConc < 1 {
		maxConc = 3
	}
	hc := cfg.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 0}
	}

	return &GotenbergClient{
		endpoint:   rawURL + "/forms/chromium/convert/html",
		timeout:    timeout,
		sem:        make(chan struct{}, maxConc),
		basicUser:  cfg.BasicAuthUser,
		basicPass:  cfg.BasicAuthPassword,
		httpClient: hc,
	}, nil
}

// RenderHTML sends index.html, optional header/footer, and local multipart assets to Gotenberg v8.
func (c *GotenbergClient) RenderHTML(ctx context.Context, req RenderHTMLRequest) ([]byte, error) {
	if c == nil || c.httpClient == nil {
		return nil, ErrPDFUnavailable
	}
	if len(bytes.TrimSpace(req.IndexHTML)) == 0 {
		return nil, errors.New("index.html content is required")
	}

	assetNames, err := validateAssetNames(req.Assets)
	if err != nil {
		return nil, err
	}

	// Acquire concurrency slot respecting caller cancellation.
	select {
	case c.sem <- struct{}{}:
		defer func() { <-c.sem }()
	case <-ctx.Done():
		return nil, fmt.Errorf("wait for pdf render slot: %w", ctx.Err())
	}

	effectiveTimeout := c.timeout
	if req.Sync && effectiveTimeout > MaxSyncTimeout {
		effectiveTimeout = MaxSyncTimeout
	}
	reqCtx, cancel := context.WithTimeout(ctx, effectiveTimeout)
	defer cancel()

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)

	if err := writeFormFile(mw, "index.html", req.IndexHTML); err != nil {
		return nil, err
	}
	if len(req.HeaderHTML) > 0 {
		if err := writeFormFile(mw, "header.html", req.HeaderHTML); err != nil {
			return nil, err
		}
	}
	if len(req.FooterHTML) > 0 {
		if err := writeFormFile(mw, "footer.html", req.FooterHTML); err != nil {
			return nil, err
		}
	}
	for _, name := range assetNames {
		if err := writeFormFile(mw, name, req.Assets[name]); err != nil {
			return nil, err
		}
	}

	fields := [][2]string{
		{"printBackground", strconv.FormatBool(req.PrintBackground)},
		{"preferCssPageSize", strconv.FormatBool(req.PreferCSSPageSize)},
		{"landscape", strconv.FormatBool(req.Landscape)},
	}
	for _, kv := range [][2]string{
		{"marginTop", req.MarginTop},
		{"marginBottom", req.MarginBottom},
		{"marginLeft", req.MarginLeft},
		{"marginRight", req.MarginRight},
		{"paperWidth", req.PaperWidth},
		{"paperHeight", req.PaperHeight},
	} {
		if strings.TrimSpace(kv[1]) != "" {
			fields = append(fields, [2]string{kv[0], strings.TrimSpace(kv[1])})
		}
	}
	for _, f := range fields {
		if err := mw.WriteField(f[0], f[1]); err != nil {
			return nil, fmt.Errorf("write multipart field %s: %w", f[0], err)
		}
	}
	if err := mw.Close(); err != nil {
		return nil, fmt.Errorf("close multipart payload: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, c.endpoint, &body)
	if err != nil {
		return nil, fmt.Errorf("build gotenberg request: %w", err)
	}
	httpReq.Header.Set("Content-Type", mw.FormDataContentType())
	if c.basicUser != "" {
		httpReq.SetBasicAuth(c.basicUser, c.basicPass)
	}

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("gotenberg render request failed: %w", redactURLErr(err))
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("gotenberg returned status %d", resp.StatusCode)
	}

	pdfBytes, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponsePDFBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read gotenberg pdf response: %w", err)
	}
	if int64(len(pdfBytes)) > MaxResponsePDFBytes {
		return nil, fmt.Errorf("gotenberg pdf exceeds maximum size of %d bytes", MaxResponsePDFBytes)
	}
	if !bytes.HasPrefix(pdfBytes, []byte("%PDF-")) {
		return nil, errors.New("gotenberg response is not a valid PDF document")
	}
	return pdfBytes, nil
}

func validateAssetNames(assets map[string][]byte) ([]string, error) {
	if len(assets) == 0 {
		return nil, nil
	}
	names := make([]string, 0, len(assets))
	for name := range assets {
		if strings.Contains(name, "..") || !safeAssetNameRe.MatchString(name) {
			return nil, fmt.Errorf("%w: %q", ErrInvalidAssetName, name)
		}
		switch strings.ToLower(name) {
		case "index.html", "header.html", "footer.html":
			return nil, fmt.Errorf("%w: reserved filename %q", ErrInvalidAssetName, name)
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}

func writeFormFile(mw *multipart.Writer, filename string, data []byte) error {
	part, err := mw.CreateFormFile("files", filename)
	if err != nil {
		return fmt.Errorf("create multipart file %s: %w", filename, err)
	}
	if _, err := part.Write(data); err != nil {
		return fmt.Errorf("write multipart file %s: %w", filename, err)
	}
	return nil
}

func redactURLErr(err error) error {
	var uErr *url.Error
	if errors.As(err, &uErr) {
		return fmt.Errorf("%s failed: %w", uErr.Op, uErr.Err)
	}
	return err
}
