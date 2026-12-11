// Package pdf renders web pages and HTML documents into PDF files with
// gomium - in the manner of html2pdf or a headless Chrome's printToPDF.
//
// A Renderer keeps a small pool of offscreen browsers on one client. Every
// job loads its source (a URL, or an HTML document with its files served from
// memory), waits until the page is ready (Browser.WaitReady) and prints it
// (Browser.PrintToPdfBytes):
//
//	r := pdf.NewRenderer(app, pdf.Config{Workers: 2})
//	defer r.Close()
//
//	doc, err := r.RenderHTML(ctx, html, gomium.LoadHTMLOptions{Assets: files, Offline: true},
//		pdf.Options{Print: gomium.PdfPrintOptions{
//			PaperWidth: gomium.PaperA4Width, PaperHeight: gomium.PaperA4Height,
//			PrintBackground: true,
//		}})
//
// The Renderer does not own the CEF application: the host starts it
// (gomium.New, Run) and drives its message loop as usual. Render calls block
// until CEF has done its part, so they must not run on the thread that pumps
// the message loop - call them from other goroutines, any number at once;
// Config.Workers of them render in parallel, the others wait for a browser.
//
// All jobs of a Renderer share one browsing profile: cookies and storage a
// page leaves behind are visible to the next job. Give the Renderer its own
// RequestContext (Config.BrowserOptions, gomium.WithRequestContext), and use
// one Renderer per tenant where that matters.
package pdf

import (
	"context"
	"errors"
	"fmt"
	"image"
	"sync"
	"time"

	"github.com/timzifer/gomium"
)

// Config configures a Renderer.
type Config struct {
	// Workers is the number of browsers rendering in parallel. Zero means 1.
	Workers int
	// ViewportWidth and ViewportHeight are the size of the offscreen view
	// in CSS pixels, what scripts see as window.innerWidth/innerHeight
	// before printing. The print layout itself follows the paper size.
	// Zero means 1280 x 800.
	ViewportWidth, ViewportHeight int
	// ClientOptions are added to the Renderer's client: a RequestHandler
	// or ResourceInterceptor (authentication headers, blocked hosts),
	// WithDevTools, ... The Renderer adds its own render handler.
	ClientOptions []gomium.ClientOption
	// BrowserOptions are added to every browser of the pool, e.g.
	// gomium.WithRequestContext for a profile of its own.
	BrowserOptions []gomium.BrowserOption
}

// Options configure one rendering job.
type Options struct {
	// Print are the PDF settings: paper, margins, header and footer, ...
	Print gomium.PdfPrintOptions
	// Ready says when the page is ready to be printed. nil means
	// DefaultReady.
	Ready *gomium.ReadyOptions
	// AllowHTTPErrors prints pages whose main document came with an HTTP
	// status of 400 or above. Without it such a job fails with *HTTPError -
	// a PDF of an error page is rarely what the caller wanted.
	AllowHTTPErrors bool
}

// DefaultReady is what a job waits for unless Options.Ready says otherwise:
// the load, no open request for half a second, web fonts and images.
var DefaultReady = gomium.ReadyOptions{
	NetworkIdle: 500 * time.Millisecond,
	Fonts:       true,
	Images:      true,
}

// HTTPError is returned for a main document with an HTTP status of 400 or
// above (see Options.AllowHTTPErrors).
type HTTPError struct {
	Status int
	URL    string
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("pdf: %s answered with HTTP %d", e.URL, e.Status)
}

// ErrClosed is returned by jobs on a closed Renderer.
var ErrClosed = errors.New("pdf: renderer closed")

// resetTimeout bounds the about:blank navigation that clears a browser
// between two jobs.
const resetTimeout = 10 * time.Second

// Renderer renders PDFs with a pool of offscreen browsers. It is safe for
// concurrent use.
type Renderer struct {
	cfg    Config
	client gomium.Client

	// idle holds the browsers ready for a job; slots holds one token per
	// browser that may still be created. A job takes from either.
	idle  chan gomium.Browser
	slots chan struct{}
	// createMu serialises NewBrowser: a client creates one browser at a
	// time
	createMu sync.Mutex

	mu     sync.Mutex
	closed bool
	done   chan struct{}
}

// NewRenderer creates a Renderer on app, which must be running. It creates
// a client of its own; the browsers follow on demand, with the first jobs.
func NewRenderer(app gomium.CefApp, cfg Config) *Renderer {
	if cfg.Workers <= 0 {
		cfg.Workers = 1
	}
	if cfg.ViewportWidth <= 0 {
		cfg.ViewportWidth = 1280
	}
	if cfg.ViewportHeight <= 0 {
		cfg.ViewportHeight = 800
	}

	options := append([]gomium.ClientOption{}, cfg.ClientOptions...)
	options = append(options, gomium.WithRenderHandler(viewOnly{
		rect: image.Rect(0, 0, cfg.ViewportWidth, cfg.ViewportHeight),
	}))

	r := &Renderer{
		cfg:    cfg,
		client: app.NewClient(options...),
		idle:   make(chan gomium.Browser, cfg.Workers),
		slots:  make(chan struct{}, cfg.Workers),
		done:   make(chan struct{}),
	}
	for i := 0; i < cfg.Workers; i++ {
		r.slots <- struct{}{}
	}
	return r
}

// RenderURL loads url and prints it once it is ready.
func (r *Renderer) RenderURL(ctx context.Context, url string, options Options) ([]byte, error) {
	return r.render(ctx, url, func(b gomium.Browser) error {
		b.LoadUrl(url)
		return nil
	}, options)
}

// RenderHTML serves html - and the files of source.Assets - from memory
// under source.BaseURL (see gomium.Browser.LoadHTML) and prints it once it
// is ready. Set source.Offline for HTML from untrusted sources.
func (r *Renderer) RenderHTML(ctx context.Context, html string, source gomium.LoadHTMLOptions, options Options) ([]byte, error) {
	base := source.BaseURL
	if base == "" {
		base = gomium.DefaultHTMLBaseURL
	}
	return r.render(ctx, base, func(b gomium.Browser) error {
		return b.LoadHTML(html, source)
	}, options)
}

func (r *Renderer) render(ctx context.Context, url string, load func(gomium.Browser) error, options Options) ([]byte, error) {
	b, err := r.acquire(ctx)
	if err != nil {
		return nil, err
	}
	healthy := true
	defer func() { r.release(b, healthy) }()

	if err := load(b); err != nil {
		return nil, err
	}

	ready := DefaultReady
	if options.Ready != nil {
		ready = *options.Ready
	}
	state, err := b.WaitReady(ctx, ready)
	if err != nil {
		return nil, err
	}
	if state.HTTPStatus >= 400 && !options.AllowHTTPErrors {
		return nil, &HTTPError{Status: state.HTTPStatus, URL: url}
	}

	doc, err := b.PrintToPdfBytes(ctx, options.Print)
	if err != nil {
		if ctx.Err() != nil {
			// the print still runs in CEF; this browser must not take
			// the next job before it is done - retire it
			healthy = false
		}
		return nil, err
	}
	return doc, nil
}

// acquire returns an idle browser or creates one, waiting for a free one if
// all are busy.
func (r *Renderer) acquire(ctx context.Context) (gomium.Browser, error) {
	if r.isClosed() {
		return nil, ErrClosed
	}
	// an idle browser first: creating one costs a renderer process
	select {
	case b := <-r.idle:
		return b, nil
	default:
	}
	select {
	case b := <-r.idle:
		return b, nil
	case <-r.slots:
		b, err := r.create(ctx)
		if err != nil {
			r.slots <- struct{}{}
			return nil, err
		}
		return b, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-r.done:
		return nil, ErrClosed
	}
}

// create makes a browser on about:blank and waits until that has loaded,
// so the job's own navigation cannot be mistaken for it.
func (r *Renderer) create(ctx context.Context) (gomium.Browser, error) {
	r.createMu.Lock()
	options := append([]gomium.BrowserOption{}, r.cfg.BrowserOptions...)
	options = append(options,
		gomium.WithInitialUrl("about:blank"),
		// nothing looks at the frames; paint as rarely as CEF allows
		gomium.WithWindowlessFrameRate(1),
	)
	b, err := r.client.NewBrowser(options...)
	r.createMu.Unlock()
	if err != nil {
		return nil, fmt.Errorf("pdf: creating a browser: %w", err)
	}
	if _, err := b.WaitReady(ctx, gomium.ReadyOptions{}); err != nil {
		_ = b.Close()
		return nil, fmt.Errorf("pdf: starting a browser: %w", err)
	}
	return b, nil
}

// release hands a browser back to the pool. A healthy one first navigates
// to about:blank - stopping the page's scripts and dropping a LoadHTML site
// - and rejoins once that has loaded; anything else retires it and frees
// its slot.
func (r *Renderer) release(b gomium.Browser, healthy bool) {
	retire := func() {
		_ = b.Close()
		select {
		case r.slots <- struct{}{}:
		default:
		}
	}
	if !healthy || r.isClosed() {
		retire()
		return
	}
	go func() {
		b.LoadUrl("about:blank")
		ctx, cancel := context.WithTimeout(context.Background(), resetTimeout)
		_, err := b.WaitReady(ctx, gomium.ReadyOptions{})
		cancel()
		if err != nil || r.isClosed() {
			retire()
			return
		}
		select {
		case r.idle <- b:
		default:
			retire() // cannot happen: idle holds Workers browsers at most
		}
	}()
}

func (r *Renderer) isClosed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.closed
}

// Close closes the browsers and the client. Jobs still running fail; new
// ones return ErrClosed. Like gomium's Client.Close it waits for CEF to
// close the browsers, pumping the message loop if called on the pumping
// thread.
func (r *Renderer) Close() error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil
	}
	r.closed = true
	close(r.done)
	r.mu.Unlock()
	return r.client.Close()
}

// viewOnly is the render handler of the pool: it gives CEF a view size and
// drops the frames.
type viewOnly struct {
	rect image.Rectangle
}

func (v viewOnly) GetViewRect() image.Rectangle  { return v.rect }
func (viewOnly) DoPaint([]gomium.DirtyArea)      {}
func (viewOnly) CursorChanged(gomium.CursorType) {}
