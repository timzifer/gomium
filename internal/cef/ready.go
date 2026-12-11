package cef

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unsafe"
)

// Readiness: WaitReady blocks until the page is ready to be printed or
// captured. It builds on state every browser tracks from CEF callbacks,
// independent of the handlers the caller installed:
//
//   - navigation: LoadUrl, LoadString, Reload and the initial URL mark a
//     navigation as pending; the main frame's commit (OnLoadStart) or its
//     failure (OnLoadError) clears the mark. OnLoadingStateChange says whether
//     the browser still loads. "Loaded" is: nothing pending, not loading.
//   - network: every resource request of the browser between
//     OnBeforeResourceLoad and OnResourceLoadComplete, by request id. This
//     covers fetch/XHR after the load event, which the load state does not.
//   - page: optional JavaScript checks (web fonts, images, an expression of
//     the caller), polled in the main frame.

// ReadyOptions selects what WaitReady waits for beyond the finished load of
// the main frame. The zero value waits for the load only.
type ReadyOptions struct {
	// NetworkIdle waits until at most NetworkIdleMaxInflight resource
	// requests of the browser have been in flight for this long. Zero
	// skips the check. 500ms matches Puppeteer's networkidle0.
	NetworkIdle time.Duration
	// NetworkIdleMaxInflight is the number of requests that may stay open
	// (0 = none). Pages with long-polling, EventSource or analytics beacons
	// never go fully idle; 2 matches Puppeteer's networkidle2.
	NetworkIdleMaxInflight int

	// Fonts waits until document.fonts.status is "loaded" (web fonts).
	Fonts bool
	// Images waits until every <img> of the document is complete (loaded or
	// failed). It switches images with loading="lazy" to eager loading
	// first - offscreen, the viewport would otherwise never reach them.
	Images bool
	// Expression is a JavaScript expression evaluated in the main frame
	// until it is truthy, e.g. `window.reportReady === true`. A thrown
	// exception counts as not yet ready; the last one is reported if ctx
	// ends first. Promises are not awaited.
	Expression string

	// PollInterval is the pause between two page checks (Fonts, Images,
	// Expression). Zero means 50ms.
	PollInterval time.Duration
}

// ReadyState describes the page WaitReady found ready.
type ReadyState struct {
	// HTTPStatus is the status of the main frame's last load, 0 if CEF
	// reported none (e.g. LoadString, file URLs). WaitReady does not treat
	// 4xx/5xx as errors - the page is loaded; the caller decides.
	HTTPStatus int
}

// LoadError reports a failed load of the main frame (DNS, refused
// connection, certificate, ...). Code is a net error code from
// net/base/net_error_list.h, e.g. -105 for ERR_NAME_NOT_RESOLVED.
type LoadError struct {
	Code int
	Text string
	URL  string
}

func (e *LoadError) Error() string {
	return fmt.Sprintf("loading %s failed: %s (%d)", e.URL, e.Text, e.Code)
}

// NotReadyError is returned when ctx ends before the page was ready. It
// says which condition was still unmet and wraps the context's error, so
// errors.Is(err, context.DeadlineExceeded) holds.
type NotReadyError struct {
	// Waiting names the unmet condition: "load", "network" (with the number
	// of open requests), "document", "fonts", "images" or "expression".
	Waiting string
	// Exception is the last exception of Expression, if any.
	Exception string
	err       error
}

func (e *NotReadyError) Error() string {
	msg := "page not ready: waiting for " + e.Waiting
	if e.Exception != "" {
		msg += " (last exception: " + e.Exception + ")"
	}
	return msg + ": " + e.err.Error()
}

func (e *NotReadyError) Unwrap() error { return e.err }

// errAborted is net::ERR_ABORTED: a navigation that was replaced by another
// one or stopped. It is not a load failure of the page that follows.
const errAborted = -3

const defaultReadyPollInterval = 50 * time.Millisecond

func (b *browser) alive() bool {
	b.Lock()
	defer b.Unlock()
	return b.ptr != nil
}

// readiness is the per-browser state behind WaitReady. Its own mutex: it
// is written from the UI and IO threads and must not wait for browser.Mutex.
type readiness struct {
	mu sync.Mutex

	navPending bool
	loading    bool
	status     int
	loadErr    *LoadError

	inflight      map[uint64]struct{}
	networkChange time.Time

	// changed is closed and replaced on every change, waking all waiters.
	changed chan struct{}
}

// notifyLocked wakes the waiters. Callers hold r.mu.
func (r *readiness) notifyLocked() {
	if r.changed != nil {
		close(r.changed)
	}
	r.changed = make(chan struct{})
}

func (r *readiness) waitChan() <-chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.changed == nil {
		r.changed = make(chan struct{})
	}
	return r.changed
}

// navigationRequested marks a navigation the embedder started.
func (r *readiness) navigationRequested() {
	r.mu.Lock()
	r.navPending = true
	r.loadErr = nil
	r.notifyLocked()
	r.mu.Unlock()
}

func (r *readiness) loadingStateChanged(isLoading bool) {
	r.mu.Lock()
	r.loading = isLoading
	r.notifyLocked()
	r.mu.Unlock()
}

// mainFrameCommitted runs on OnLoadStart of the main frame: a new document.
func (r *readiness) mainFrameCommitted() {
	r.mu.Lock()
	r.navPending = false
	// loadErr stays: a failed navigation may commit an error page
	r.status = 0
	// requests of the previous document that never reported completion
	// must not hold the new one back; the navigation request itself may
	// still complete later, which removes nothing
	clear(r.inflight)
	r.networkChange = time.Now()
	r.notifyLocked()
	r.mu.Unlock()
}

func (r *readiness) mainFrameLoaded(status int) {
	r.mu.Lock()
	r.status = status
	r.notifyLocked()
	r.mu.Unlock()
}

func (r *readiness) mainFrameFailed(code int, text, url string) {
	r.mu.Lock()
	r.navPending = false
	if code != errAborted {
		r.loadErr = &LoadError{Code: code, Text: text, URL: url}
	}
	r.notifyLocked()
	r.mu.Unlock()
}

func (r *readiness) requestStarted(id uint64) {
	r.mu.Lock()
	if r.inflight == nil {
		r.inflight = make(map[uint64]struct{})
	}
	r.inflight[id] = struct{}{}
	r.networkChange = time.Now()
	r.notifyLocked()
	r.mu.Unlock()
}

func (r *readiness) requestFinished(id uint64) {
	r.mu.Lock()
	if _, ok := r.inflight[id]; ok {
		delete(r.inflight, id)
		r.networkChange = time.Now()
		r.notifyLocked()
	}
	r.mu.Unlock()
}

// check evaluates the tracked conditions. It returns the unmet one ("" when
// all hold), how long to wait before the network condition may hold (0 =
// wait for a change), the load error and the HTTP status.
func (r *readiness) check(options ReadyOptions, now time.Time) (waiting string, retryIn time.Duration, loadErr *LoadError, status int) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.loadErr != nil && !r.navPending {
		return "", 0, r.loadErr, r.status
	}
	if r.navPending || r.loading {
		return "load", 0, nil, r.status
	}
	if options.NetworkIdle > 0 {
		open := len(r.inflight)
		if open > options.NetworkIdleMaxInflight {
			return fmt.Sprintf("network (%d open requests)", open), 0, nil, r.status
		}
		if quiet := now.Sub(r.networkChange); quiet < options.NetworkIdle {
			return fmt.Sprintf("network (%d open requests)", open), options.NetworkIdle - quiet, nil, r.status
		}
	}
	return "", 0, nil, r.status
}

func (o ReadyOptions) needsPageCheck() bool {
	return o.Fonts || o.Images || strings.TrimSpace(o.Expression) != ""
}

// pageCheckScript returns a script that evaluates to "" when the page
// conditions hold and to the name of the first unmet one otherwise.
func (o ReadyOptions) pageCheckScript() string {
	var b strings.Builder
	b.WriteString("(function(){\n")
	b.WriteString("if (document.readyState !== 'complete') return 'document';\n")
	if o.Fonts {
		b.WriteString("if (document.fonts && document.fonts.status !== 'loaded') return 'fonts';\n")
	}
	if o.Images {
		b.WriteString("var imgs = document.images;\n")
		b.WriteString("for (var i = 0; i < imgs.length; i++) { if (imgs[i].loading === 'lazy') imgs[i].loading = 'eager'; }\n")
		b.WriteString("for (var i = 0; i < imgs.length; i++) { if (!imgs[i].complete) return 'images'; }\n")
	}
	if expr := strings.TrimSpace(o.Expression); expr != "" {
		// the newlines keep a trailing line comment in expr from eating
		// the closing parenthesis
		b.WriteString("if (!(\n")
		b.WriteString(expr)
		b.WriteString("\n)) return 'expression';\n")
	}
	b.WriteString("return '';\n})()")
	return b.String()
}

// WaitReady blocks until the page is ready (see ReadyOptions) or ctx ends.
func (b *browser) WaitReady(ctx context.Context, options ReadyOptions) (ReadyState, error) {
	if options.NetworkIdleMaxInflight < 0 {
		return ReadyState{}, errors.New("wait ready: negative NetworkIdleMaxInflight")
	}
	poll := options.PollInterval
	if poll <= 0 {
		poll = defaultReadyPollInterval
	}
	pageCheck := ""
	if options.needsPageCheck() {
		pageCheck = options.pageCheckScript()
	}

	var lastException string
	notReady := func(waiting string) error {
		return &NotReadyError{Waiting: waiting, Exception: lastException, err: ctx.Err()}
	}

	for {
		if !b.alive() {
			return ReadyState{}, &BrowserNotInitialized{}
		}

		// take the wake-up channel before checking, so a change between
		// the check and the wait is not missed
		changed := b.ready.waitChan()
		waiting, retryIn, loadErr, status := b.ready.check(options, time.Now())
		if loadErr != nil {
			return ReadyState{HTTPStatus: status}, loadErr
		}

		if waiting == "" && pageCheck != "" {
			unmet, exception, err := b.evaluatePageCheck(ctx, pageCheck)
			if err != nil {
				return ReadyState{}, err
			}
			if exception != "" {
				lastException = exception
				unmet = "expression"
			}
			if unmet != "" {
				waiting = unmet
				retryIn = poll
			} else if again, _, _, _ := b.ready.check(options, time.Now()); again != "" {
				// the page started loading again while it was checked
				// (a script redirect): start over
				continue
			}
		}

		if waiting == "" {
			return ReadyState{HTTPStatus: status}, nil
		}

		var timer *time.Timer
		var fired <-chan time.Time
		if retryIn > 0 {
			timer = time.NewTimer(retryIn)
			fired = timer.C
		}
		select {
		case <-ctx.Done():
			return ReadyState{HTTPStatus: status}, notReady(waiting)
		case <-changed:
		case <-fired:
		}
		if timer != nil {
			timer.Stop()
		}
	}
}

// evaluatePageCheck runs the page check script in the main frame. It
// returns the unmet condition, or the exception the script threw. A frame
// without a V8 context yet (right after a commit) counts as "document".
func (b *browser) evaluatePageCheck(ctx context.Context, script string) (unmet string, exception string, err error) {
	ptr := b.retainPtr()
	if ptr == nil {
		return "", "", &BrowserNotInitialized{}
	}
	frame := cefBrowser{cStruct: ptr}.MainFrame()
	releaseBase(unsafe.Pointer(ptr))
	if frame == nil || !frame.IsValid() {
		if frame != nil {
			frame.Release()
		}
		return "document", "", nil
	}

	type answer struct {
		result *Exported
		err    *ExceptionError
	}
	answers := make(chan answer, 1)
	dispatchErr := frame.ExecuteJavaScriptWithResult(script, nil, 0, func(result *Exported, err *ExceptionError) {
		answers <- answer{result, err}
	})
	frame.Release()
	if dispatchErr != nil {
		// the renderer is not reachable (yet); try again on the next poll
		return "document", "", nil
	}

	select {
	case <-ctx.Done():
		return "document", "", nil
	case a := <-answers:
		if a.err != nil {
			if a.err.Message == "no v8 context for frame" {
				return "document", "", nil
			}
			return "", a.err.Message, nil
		}
		s, _ := a.result.Native().(string)
		return s, "", nil
	}
}
