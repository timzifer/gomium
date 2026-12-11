package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sync/atomic"
	"time"

	gomium "github.com/timzifer/gomium"
)

// GOMIUM_READY_TEST=1: exercises Browser.WaitReady against a local server
// whose resources answer late - a fetch after the load event, a lazy image
// below the fold, a web font - so each option has something to wait for.
// Every check verifies on the server side that the awaited request really
// finished when WaitReady returned.

func readyProbeEnabled() bool { return os.Getenv("GOMIUM_READY_TEST") != "" }

// readyProbeDelay is how late the slow resources answer.
const readyProbeDelay = 400 * time.Millisecond

type readyProbeServer struct {
	base                          string
	dataServed, imageServed, font atomic.Int32
}

const readyProbePage = `<!doctype html>
<html><head><title>ready probe</title>
<style>
@font-face { font-family: ProbeFont; src: url(/slow-font?n=%[1]d); }
body { font-family: ProbeFont, sans-serif; }
</style></head>
<body>
<h1>ready probe %[1]d</h1>
<div style="height: 6000px"></div>
<img loading="lazy" src="/slow-image?n=%[1]d" width="10" height="10">
<script>
window.addEventListener('load', function () {
  setTimeout(function () {
    fetch('/slow-data?n=%[1]d').then(function (r) { return r.text(); }).then(function () {
      setTimeout(function () { window.appReady = true; }, 200);
    });
  }, 100);
});
</script>
</body></html>`

func startReadyProbeServer(logger *slog.Logger) (*readyProbeServer, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	s := &readyProbeServer{base: "http://" + ln.Addr().String()}
	mux := http.NewServeMux()
	mux.HandleFunc("/page", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, readyProbePage, time.Now().UnixNano())
	})
	slow := func(counter *atomic.Int32, contentType string, body []byte) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(readyProbeDelay)
			w.Header().Set("Content-Type", contentType)
			w.Header().Set("Cache-Control", "no-store")
			_, _ = w.Write(body)
			counter.Add(1)
		}
	}
	// a 1x1 GIF
	gif := []byte{0x47, 0x49, 0x46, 0x38, 0x39, 0x61, 0x01, 0x00, 0x01, 0x00, 0x80, 0x00, 0x00, 0xff, 0xff, 0xff,
		0x00, 0x00, 0x00, 0x21, 0xf9, 0x04, 0x01, 0x00, 0x00, 0x00, 0x00, 0x2c, 0x00, 0x00, 0x00, 0x00,
		0x01, 0x00, 0x01, 0x00, 0x00, 0x02, 0x02, 0x44, 0x01, 0x00, 0x3b}
	mux.HandleFunc("/slow-data", slow(&s.dataServed, "text/plain", []byte("ok")))
	mux.HandleFunc("/slow-image", slow(&s.imageServed, "image/gif", gif))
	// not a real font: the face fails to load, which still settles
	// document.fonts.status - all WaitReady needs
	mux.HandleFunc("/slow-font", slow(&s.font, "font/woff2", []byte("not a font")))
	go func() {
		if err := http.Serve(ln, mux); err != nil {
			logger.Debug("ready-test: server stopped", "err", err)
		}
	}()
	return s, nil
}

func runReadyProbe(logger *slog.Logger, br gomium.Browser) {
	server, err := startReadyProbeServer(logger)
	if err != nil {
		logger.Error("ready-test: no server", "err", err)
		return
	}
	wait := func(options gomium.ReadyOptions, timeout time.Duration) (gomium.ReadyState, time.Duration, error) {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		start := time.Now()
		state, err := br.WaitReady(ctx, options)
		return state, time.Since(start), err
	}
	load := func() (data, image, font int32) {
		data, image, font = server.dataServed.Load(), server.imageServed.Load(), server.font.Load()
		br.LoadUrl(server.base + "/page")
		return
	}

	// 1. the load alone, straight after LoadUrl
	load()
	state, took, err := wait(gomium.ReadyOptions{}, 10*time.Second)
	if err != nil || state.HTTPStatus != 200 {
		logger.Error("ready-test: load failed", "err", err, "status", state.HTTPStatus)
		return
	}
	logger.Info("ready-test: load ok", "status", state.HTTPStatus, "took", took)

	// 2. network idle: the fetch after the load event must be done
	data, _, _ := load()
	_, took, err = wait(gomium.ReadyOptions{NetworkIdle: 300 * time.Millisecond}, 10*time.Second)
	if err != nil || server.dataServed.Load() == data {
		logger.Error("ready-test: network idle returned before the fetch finished", "err", err)
	} else {
		logger.Info("ready-test: network idle ok", "took", took)
	}

	// 3. images and fonts: the lazy image below the fold must be loaded
	_, image, font := load()
	_, took, err = wait(gomium.ReadyOptions{Images: true, Fonts: true}, 10*time.Second)
	switch {
	case err != nil:
		logger.Error("ready-test: images/fonts failed", "err", err)
	case server.imageServed.Load() == image:
		logger.Error("ready-test: images returned before the lazy image loaded")
	case server.font.Load() == font:
		logger.Error("ready-test: fonts returned before the font loaded")
	default:
		logger.Info("ready-test: images and fonts ok", "took", took)
	}

	// 4. an expression of the page
	data, _, _ = load()
	_, took, err = wait(gomium.ReadyOptions{Expression: "window.appReady === true"}, 10*time.Second)
	if err != nil || server.dataServed.Load() == data {
		logger.Error("ready-test: expression failed", "err", err)
	} else {
		logger.Info("ready-test: expression ok", "took", took)
	}

	// 5. an unmet condition ends with the context and names itself
	_, _, err = wait(gomium.ReadyOptions{Expression: "false"}, 500*time.Millisecond)
	var notReady *gomium.NotReadyError
	if errors.As(err, &notReady) && notReady.Waiting == "expression" && errors.Is(err, context.DeadlineExceeded) {
		logger.Info("ready-test: not ready reported", "err", err)
	} else {
		logger.Error("ready-test: unmet condition not reported", "err", err)
	}

	// 6. end to end: ready, then print
	load()
	if _, took, err := wait(gomium.ReadyOptions{NetworkIdle: 300 * time.Millisecond, Fonts: true, Images: true}, 10*time.Second); err != nil {
		logger.Error("ready-test: ready before print failed", "err", err)
	} else {
		start := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		pdf, err := br.PrintToPdfBytes(ctx, gomium.PdfPrintOptions{PrintBackground: true})
		cancel()
		if err != nil || !bytes.HasPrefix(pdf, []byte("%PDF-")) {
			logger.Error("ready-test: print after ready failed", "err", err)
		} else {
			logger.Info("ready-test: pdf after ready", "size", len(pdf), "ready", took, "print", time.Since(start))
		}
	}

	// 7. a refused connection is a LoadError, not a timeout
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		logger.Error("ready-test: no port", "err", err)
		return
	}
	refusedURL := "http://" + closed.Addr().String() + "/"
	_ = closed.Close()
	br.LoadUrl(refusedURL)
	_, _, err = wait(gomium.ReadyOptions{}, 10*time.Second)
	var loadErr *gomium.LoadError
	if errors.As(err, &loadErr) {
		logger.Info("ready-test: load error reported", "code", loadErr.Code, "text", loadErr.Text)
	} else {
		logger.Error("ready-test: load error not reported", "err", err)
	}
}
