package pdf

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/timzifer/gomium"
)

// fakeBrowser implements the Browser methods the Renderer uses; the
// embedded interface panics on anything else.
type fakeBrowser struct {
	gomium.Browser
	app *fakeApp

	mu      sync.Mutex
	loaded  []string
	closed  bool
	html    string
	printed int
}

func (b *fakeBrowser) LoadUrl(url string) {
	b.mu.Lock()
	b.loaded = append(b.loaded, url)
	b.mu.Unlock()
}

func (b *fakeBrowser) LoadHTML(html string, _ gomium.LoadHTMLOptions) error {
	b.mu.Lock()
	b.html = html
	b.mu.Unlock()
	return nil
}

func (b *fakeBrowser) WaitReady(ctx context.Context, options gomium.ReadyOptions) (gomium.ReadyState, error) {
	b.mu.Lock()
	last := ""
	if len(b.loaded) > 0 {
		last = b.loaded[len(b.loaded)-1]
	}
	b.mu.Unlock()
	if last == "about:blank" || last == "" {
		return gomium.ReadyState{}, nil
	}
	if b.app.readyDelay > 0 {
		select {
		case <-time.After(b.app.readyDelay):
		case <-ctx.Done():
			return gomium.ReadyState{}, ctx.Err()
		}
	}
	return gomium.ReadyState{HTTPStatus: b.app.status}, nil
}

func (b *fakeBrowser) PrintToPdfBytes(ctx context.Context, _ gomium.PdfPrintOptions) ([]byte, error) {
	n := b.app.printing.Add(1)
	defer b.app.printing.Add(-1)
	for {
		max := b.app.maxPrinting.Load()
		if n <= max || b.app.maxPrinting.CompareAndSwap(max, n) {
			break
		}
	}
	if b.app.printDelay > 0 {
		select {
		case <-time.After(b.app.printDelay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	b.mu.Lock()
	b.printed++
	b.mu.Unlock()
	return []byte("%PDF-fake"), nil
}

func (b *fakeBrowser) Close() error {
	b.mu.Lock()
	b.closed = true
	b.mu.Unlock()
	b.app.closedBrowsers.Add(1)
	return nil
}

type fakeApp struct {
	gomium.CefApp
	status     int
	readyDelay time.Duration
	printDelay time.Duration
	createErr  error

	created        atomic.Int32
	closedBrowsers atomic.Int32
	printing       atomic.Int32
	maxPrinting    atomic.Int32
	clientClosed   atomic.Bool
}

func (a *fakeApp) NewClient(...gomium.ClientOption) gomium.Client { return &fakeClient{app: a} }

type fakeClient struct{ app *fakeApp }

func (c *fakeClient) NewBrowser(...gomium.BrowserOption) (gomium.Browser, error) {
	if c.app.createErr != nil {
		return nil, c.app.createErr
	}
	c.app.created.Add(1)
	return &fakeBrowser{app: c.app}, nil
}

func (c *fakeClient) Close() error {
	c.app.clientClosed.Store(true)
	return nil
}

func TestRenderURL(t *testing.T) {
	app := &fakeApp{status: 200}
	r := NewRenderer(app, Config{})
	defer r.Close()

	doc, err := r.RenderURL(context.Background(), "https://example.com/", Options{})
	if err != nil || string(doc) != "%PDF-fake" {
		t.Fatalf("got %q, %v", doc, err)
	}
	// the browser is reused for the next job
	if _, err := r.RenderURL(context.Background(), "https://example.com/2", Options{}); err != nil {
		t.Fatal(err)
	}
	if n := app.created.Load(); n != 1 {
		t.Fatalf("created %d browsers, want 1", n)
	}
}

func TestRenderHTML(t *testing.T) {
	app := &fakeApp{}
	r := NewRenderer(app, Config{})
	defer r.Close()
	if _, err := r.RenderHTML(context.Background(), "<p>x</p>", gomium.LoadHTMLOptions{}, Options{}); err != nil {
		t.Fatal(err)
	}
}

func TestHTTPError(t *testing.T) {
	app := &fakeApp{status: 404}
	r := NewRenderer(app, Config{})
	defer r.Close()

	_, err := r.RenderURL(context.Background(), "https://example.com/missing", Options{})
	var httpErr *HTTPError
	if !errors.As(err, &httpErr) || httpErr.Status != 404 {
		t.Fatalf("want HTTPError 404, got %v", err)
	}
	if _, err := r.RenderURL(context.Background(), "https://example.com/missing", Options{AllowHTTPErrors: true}); err != nil {
		t.Fatalf("AllowHTTPErrors: %v", err)
	}
}

func TestWorkersLimitParallelism(t *testing.T) {
	app := &fakeApp{status: 200, printDelay: 50 * time.Millisecond}
	r := NewRenderer(app, Config{Workers: 2})
	defer r.Close()

	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := r.RenderURL(context.Background(), "https://example.com/", Options{}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n := app.created.Load(); n > 2 {
		t.Errorf("created %d browsers, want at most 2", n)
	}
	if n := app.maxPrinting.Load(); n > 2 {
		t.Errorf("%d prints at once, want at most 2", n)
	}
}

func TestWaitingJobHonoursContext(t *testing.T) {
	app := &fakeApp{status: 200, printDelay: 300 * time.Millisecond}
	r := NewRenderer(app, Config{Workers: 1})
	defer r.Close()

	go r.RenderURL(context.Background(), "https://example.com/slow", Options{})
	time.Sleep(50 * time.Millisecond)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := r.RenderURL(ctx, "https://example.com/", Options{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want DeadlineExceeded while the only browser is busy, got %v", err)
	}
}

func TestAbandonedPrintRetiresBrowser(t *testing.T) {
	app := &fakeApp{status: 200, printDelay: time.Second}
	r := NewRenderer(app, Config{Workers: 1})
	defer r.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := r.RenderURL(ctx, "https://example.com/", Options{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v", err)
	}
	if n := app.closedBrowsers.Load(); n != 1 {
		t.Fatalf("closed %d browsers, want the abandoned one", n)
	}
	// its slot is free again: the next job gets a new browser
	app.printDelay = 0
	if _, err := r.RenderURL(context.Background(), "https://example.com/", Options{}); err != nil {
		t.Fatal(err)
	}
	if n := app.created.Load(); n != 2 {
		t.Fatalf("created %d browsers, want 2", n)
	}
}

func TestReadyTimeoutKeepsBrowser(t *testing.T) {
	app := &fakeApp{status: 200, readyDelay: time.Second}
	r := NewRenderer(app, Config{Workers: 1})
	defer r.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := r.RenderURL(ctx, "https://example.com/", Options{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v", err)
	}
	app.readyDelay = 0
	if _, err := r.RenderURL(context.Background(), "https://example.com/", Options{}); err != nil {
		t.Fatal(err)
	}
	if n := app.created.Load(); n != 1 {
		t.Fatalf("created %d browsers, want the first one reused", n)
	}
}

func TestCreateErrorFreesSlot(t *testing.T) {
	app := &fakeApp{createErr: errors.New("boom")}
	r := NewRenderer(app, Config{Workers: 1})
	defer r.Close()

	for i := 0; i < 2; i++ {
		if _, err := r.RenderURL(context.Background(), "https://example.com/", Options{}); err == nil {
			t.Fatal("want an error")
		}
	}
}

func TestClose(t *testing.T) {
	app := &fakeApp{status: 200}
	r := NewRenderer(app, Config{})
	if _, err := r.RenderURL(context.Background(), "https://example.com/", Options{}); err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if !app.clientClosed.Load() {
		t.Fatal("client not closed")
	}
	if _, err := r.RenderURL(context.Background(), "https://example.com/", Options{}); !errors.Is(err, ErrClosed) {
		t.Fatalf("want ErrClosed, got %v", err)
	}
	if err := r.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}
