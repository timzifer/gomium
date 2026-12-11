package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	gomium "github.com/timzifer/gomium"
	"github.com/timzifer/gomium/pdf"
)

// GOMIUM_PERMISSION_TEST=1: a public origin (LoadHTML's default base)
// loads an image from a server on 127.0.0.1 - Chromium's Local Network
// Access - and asks for geolocation. Without a PermissionHandler both are
// denied and the page finishes loading; with a policy allowing the local
// network the image arrives, geolocation is still denied.

func permissionProbeEnabled() bool { return os.Getenv("GOMIUM_PERMISSION_TEST") != "" }

const permissionProbePage = `<!doctype html><title>permission probe</title>
<img id="local" src="SERVER/pixel.gif?n=N">
<script>
navigator.geolocation.getCurrentPosition(
  function () { window.geo = 'granted'; },
  function (e) { window.geo = e.code === 1 ? 'denied' : 'error ' + e.code; });
</script>`

// permissionRecorder logs every prompt and hands it on.
type permissionRecorder struct {
	gomium.PermissionHandler
	mu      sync.Mutex
	prompts []gomium.PermissionPrompt
}

func (r *permissionRecorder) OnShowPermissionPrompt(b gomium.Browser, prompt gomium.PermissionPrompt, cb gomium.PermissionPromptCallback) bool {
	r.mu.Lock()
	r.prompts = append(r.prompts, prompt)
	r.mu.Unlock()
	return r.PermissionHandler.OnShowPermissionPrompt(b, prompt, cb)
}

func (r *permissionRecorder) asked(p gomium.PermissionType) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, prompt := range r.prompts {
		if prompt.Permissions&p != 0 {
			return true
		}
	}
	return false
}

func runPermissionProbe(logger *slog.Logger, app gomium.CefApp) {
	var hits atomic.Int32
	gif := []byte{0x47, 0x49, 0x46, 0x38, 0x39, 0x61, 0x01, 0x00, 0x01, 0x00, 0x80, 0x00, 0x00, 0xff, 0xff, 0xff,
		0x00, 0x00, 0x00, 0x21, 0xf9, 0x04, 0x01, 0x00, 0x00, 0x00, 0x00, 0x2c, 0x00, 0x00, 0x00, 0x00,
		0x01, 0x00, 0x01, 0x00, 0x00, 0x02, 0x02, 0x44, 0x01, 0x00, 0x3b}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		logger.Error("permission-test: no server", "err", err)
		return
	}
	go func() {
		_ = http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Type", "image/gif")
			w.Header().Set("Cache-Control", "no-store")
			_, _ = w.Write(gif)
		}))
	}()
	page := func(n string) string {
		return strings.NewReplacer("SERVER", "http://"+ln.Addr().String(), "N", n).Replace(permissionProbePage)
	}
	// every case on an origin of its own, new in every run: Chromium
	// remembers accepted and denied prompts per origin in the profile, and
	// the in-memory contexts of NewRequestContext inherit what the global
	// profile on disk blocks
	run := time.Now().UnixNano()
	render := func(r *pdf.Renderer, n, ready string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, err := r.RenderHTML(ctx, page(n), gomium.LoadHTMLOptions{BaseURL: fmt.Sprintf("https://case%s-%d.invalid/", n, run)}, pdf.Options{
			Ready: &gomium.ReadyOptions{Expression: ready},
		})
		return err
	}

	// in-memory profiles: decisions Chromium remembers must not leak in
	// from an earlier run; cases 1 and 3 share one to test exactly that
	profile := func() []gomium.BrowserOption {
		rc, err := gomium.NewRequestContext()
		if err != nil {
			logger.Error("permission-test: no request context", "err", err)
			return nil
		}
		return []gomium.BrowserOption{gomium.WithRequestContext(rc)}
	}
	shared := profile()

	// 1. no PermissionHandler: denied, and the page does not hang
	plain := pdf.NewRenderer(app, pdf.Config{BrowserOptions: shared})
	before := hits.Load()
	err = render(plain, "1", "window.geo === 'denied' && document.getElementById('local').complete && document.getElementById('local').naturalWidth === 0")
	_ = plain.Close()
	switch {
	case err != nil:
		logger.Error("permission-test: default did not settle", "err", err)
	case hits.Load() != before:
		logger.Error("permission-test: default let the local request through", "hits", hits.Load()-before)
	default:
		logger.Info("permission-test: default refused")
	}

	// 2. policy allowing the local network
	recorder := &permissionRecorder{PermissionHandler: permissionPolicyHandler()}
	allowing := pdf.NewRenderer(app, pdf.Config{BrowserOptions: profile(), ClientOptions: []gomium.ClientOption{gomium.WithPermissionHandler(recorder)}})
	before = hits.Load()
	err = render(allowing, "2", "window.geo === 'denied' && document.getElementById('local').naturalWidth === 1")
	_ = allowing.Close()
	switch {
	case err != nil:
		logger.Error("permission-test: policy did not settle", "err", err, "prompts", recorder.prompts)
	case hits.Load() == before:
		logger.Error("permission-test: policy did not let the local request through")
	default:
		logger.Info("permission-test: local network allowed", "prompts", recorder.prompts)
	}
	// 3. the default decision is not remembered: a handler installed
	// later is asked for the same origin again (case 1's)
	later := &permissionRecorder{PermissionHandler: permissionPolicyHandler()}
	again := pdf.NewRenderer(app, pdf.Config{BrowserOptions: shared, ClientOptions: []gomium.ClientOption{gomium.WithPermissionHandler(later)}})
	err = render(again, "1", "window.geo === 'denied' && document.getElementById('local').naturalWidth === 1")
	_ = again.Close()
	if err == nil && later.asked(gomium.PermissionLoopbackNetwork) {
		logger.Info("permission-test: default not remembered")
	} else {
		logger.Error("permission-test: default decision was remembered", "err", err, "prompts", later.prompts)
	}

	// 4. the real WithPermissionPolicy
	viaPolicy := pdf.NewRenderer(app, pdf.Config{BrowserOptions: profile(), ClientOptions: []gomium.ClientOption{
		gomium.WithPermissionPolicy(gomium.PermissionAnyLocalNetwork, 0),
	}})
	before = hits.Load()
	err = render(viaPolicy, "4", "window.geo === 'denied' && document.getElementById('local').naturalWidth === 1")
	_ = viaPolicy.Close()
	if err == nil && hits.Load() != before {
		logger.Info("permission-test: WithPermissionPolicy ok")
	} else {
		logger.Error("permission-test: WithPermissionPolicy failed", "err", err)
	}

	if recorder.asked(gomium.PermissionGeolocation) {
		logger.Info("permission-test: geolocation prompt seen")
	} else {
		logger.Error("permission-test: no geolocation prompt", "prompts", recorder.prompts)
	}
}

// permissionPolicyHandler returns the handler WithPermissionPolicy installs,
// to wrap it in the recorder.
func permissionPolicyHandler() gomium.PermissionHandler {
	return policyAllowingLocalNetwork{}
}

type policyAllowingLocalNetwork struct{}

func (policyAllowingLocalNetwork) OnShowPermissionPrompt(_ gomium.Browser, prompt gomium.PermissionPrompt, cb gomium.PermissionPromptCallback) bool {
	if prompt.Permissions&^gomium.PermissionAnyLocalNetwork == 0 {
		cb.Continue(gomium.PermissionAccept)
	} else {
		cb.Continue(gomium.PermissionDismiss)
	}
	return true
}

func (policyAllowingLocalNetwork) OnDismissPermissionPrompt(gomium.Browser, uint64, gomium.PermissionResult) {
}

func (policyAllowingLocalNetwork) OnRequestMediaAccessPermission(_ gomium.Browser, _ string, _ gomium.MediaPermission, cb gomium.MediaAccessCallback) bool {
	cb.Cancel()
	return true
}
