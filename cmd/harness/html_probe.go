package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing/fstest"
	"time"

	gomium "github.com/timzifer/gomium"
)

// GOMIUM_HTML_TEST=1: exercises Browser.LoadHTML - a document with
// stylesheet, image, script and fetch() served from memory, under the
// default and under a real-looking base URL; a file missing from Assets
// falling through to the real server; Offline blocking a request to a local
// server that counts its hits.

func htmlProbeEnabled() bool { return os.Getenv("GOMIUM_HTML_TEST") != "" }

const htmlProbeDocument = `<!doctype html>
<html><head><title>html probe</title>
<link rel="stylesheet" href="css/site.css">
<script src="js/app.js"></script>
</head>
<body>
<h1>in-memory document</h1>
<img id="local" src="img/pixel.gif">
EXTRA
</body></html>`

// htmlProbeReady is true once every in-memory resource arrived: the
// stylesheet applied, the image decoded, the script ran and its fetch()
// of a JSON asset answered.
const htmlProbeReady = `getComputedStyle(document.querySelector('h1')).color === 'rgb(0, 128, 0)' &&
document.getElementById('local').naturalWidth === 1 &&
window.appData === 42`

var htmlProbeGIF = []byte{0x47, 0x49, 0x46, 0x38, 0x39, 0x61, 0x01, 0x00, 0x01, 0x00, 0x80, 0x00, 0x00, 0xff, 0xff, 0xff,
	0x00, 0x00, 0x00, 0x21, 0xf9, 0x04, 0x01, 0x00, 0x00, 0x00, 0x00, 0x2c, 0x00, 0x00, 0x00, 0x00,
	0x01, 0x00, 0x01, 0x00, 0x00, 0x02, 0x02, 0x44, 0x01, 0x00, 0x3b}

func htmlProbeAssets() fstest.MapFS {
	return fstest.MapFS{
		"css/site.css":     {Data: []byte("h1 { color: rgb(0, 128, 0); }")},
		"img/pixel.gif":    {Data: htmlProbeGIF},
		"js/app.js":        {Data: []byte("fetch('data/values.json').then(function (r) { return r.json(); }).then(function (v) { window.appData = v.answer; });")},
		"data/values.json": {Data: []byte(`{"answer": 42}`)},
	}
}

func htmlProbeDoc(extra string) string {
	return strings.ReplaceAll(htmlProbeDocument, "EXTRA", extra)
}

func runHTMLProbe(logger *slog.Logger, br gomium.Browser) {
	// the real server: counts its hits
	var serverHits atomic.Int32
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		logger.Error("html-test: no server", "err", err)
		return
	}
	go func() {
		_ = http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			serverHits.Add(1)
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Type", "image/gif")
			_, _ = w.Write(htmlProbeGIF)
		}))
	}()
	server := "http://" + ln.Addr().String()

	wait := func(expression string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		_, err := br.WaitReady(ctx, gomium.ReadyOptions{Expression: expression, NetworkIdle: 200 * time.Millisecond})
		return err
	}
	load := func(name, extra string, options gomium.LoadHTMLOptions, ready string) bool {
		options.Assets = htmlProbeAssets()
		if err := br.LoadHTML(htmlProbeDoc(extra), options); err != nil {
			logger.Error("html-test: LoadHTML failed", "case", name, "err", err)
			return false
		}
		if err := wait(htmlProbeReady + " && " + ready); err != nil {
			logger.Error("html-test: site incomplete", "case", name, "err", err)
			return false
		}
		return true
	}

	// 1. default base URL
	if load("default", "", gomium.LoadHTMLOptions{}, "location.href === '"+gomium.DefaultHTMLBaseURL+"'") {
		logger.Info("html-test: default base ok")
	}

	// 2. a real-looking base URL in a subdirectory: the document keeps it
	// as its origin, relative URLs resolve below it
	base := "https://reports.example.com/2026/q3.html"
	if load("custom", "", gomium.LoadHTMLOptions{BaseURL: base},
		"location.href === '"+base+"' && location.origin === 'https://reports.example.com'") {
		logger.Info("html-test: custom base ok")
	}

	// 3. a file missing from Assets falls through to the real server of
	// the base URL. The base is the server itself: a public origin (like
	// the default base) asking for 127.0.0.1 would wait for Chromium's
	// local network access permission instead.
	before := serverHits.Load()
	if load("fallthrough", `<img id="remote" src="img/remote.gif">`, gomium.LoadHTMLOptions{BaseURL: server + "/site/index.html"},
		"document.getElementById('remote').naturalWidth === 1") {
		if serverHits.Load() == before {
			logger.Error("html-test: missing asset did not reach the server")
		} else {
			logger.Info("html-test: fallthrough ok")
		}
	}

	// 4. Offline: the same document, the missing asset is never requested
	before = serverHits.Load()
	if load("offline", `<img id="remote" src="img/remote.gif">`, gomium.LoadHTMLOptions{BaseURL: server + "/site/index.html", Offline: true},
		"document.getElementById('remote').complete && document.getElementById('remote').naturalWidth === 0") {
		if hits := serverHits.Load() - before; hits != 0 {
			logger.Error("html-test: offline let requests through", "hits", hits)
		} else {
			logger.Info("html-test: offline blocked request")
		}
	}

	// 5. LoadUrl unmounts the site: the default base no longer answers
	br.LoadUrl(gomium.DefaultHTMLBaseURL)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	_, err = br.WaitReady(ctx, gomium.ReadyOptions{})
	cancel()
	var loadErr *gomium.LoadError
	if errors.As(err, &loadErr) {
		logger.Info("html-test: site unmounted", "code", loadErr.Code)
	} else {
		logger.Error("html-test: site still answers after LoadUrl", "err", err)
	}
}
