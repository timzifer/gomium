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
	"sync"
	"testing/fstest"
	"time"

	gomium "github.com/timzifer/gomium"
	"github.com/timzifer/gomium/pdf"
)

// GOMIUM_RENDERER_TEST=1: the pdf package on the harness app - a pool of
// two browsers on a client of its own, six jobs at once (URLs of a local
// server and in-memory HTML), an HTTP error, and Close.

func rendererProbeEnabled() bool { return os.Getenv("GOMIUM_RENDERER_TEST") != "" }

func runRendererProbe(logger *slog.Logger, app gomium.CefApp) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		logger.Error("renderer-test: no server", "err", err)
		return
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/page", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, "<!doctype html><title>page %s</title><h1>page %s</h1>", r.URL.Query().Get("n"), r.URL.Query().Get("n"))
	})
	go func() { _ = http.Serve(ln, mux) }()
	server := "http://" + ln.Addr().String()

	r := pdf.NewRenderer(app, pdf.Config{Workers: 2})
	printOptions := pdf.Options{Print: gomium.PdfPrintOptions{PaperWidth: gomium.PaperA4Width, PaperHeight: gomium.PaperA4Height}}

	// six jobs on two browsers
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	start := time.Now()
	var wg sync.WaitGroup
	errs := make(chan error, 6)
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			var doc []byte
			var err error
			if i%2 == 0 {
				doc, err = r.RenderURL(ctx, fmt.Sprintf("%s/page?n=%d", server, i), printOptions)
			} else {
				doc, err = r.RenderHTML(ctx, `<!doctype html><link rel="stylesheet" href="s.css"><h1>memory</h1>`,
					gomium.LoadHTMLOptions{Assets: fstest.MapFS{"s.css": {Data: []byte("h1{color:red}")}}, Offline: true}, printOptions)
			}
			if err == nil && !bytes.HasPrefix(doc, []byte("%PDF-")) {
				err = errors.New("not a pdf")
			}
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	failed := 0
	for err := range errs {
		if err != nil {
			failed++
			logger.Error("renderer-test: job failed", "err", err)
		}
	}
	if failed == 0 {
		logger.Info("renderer-test: six jobs ok", "took", time.Since(start))
	}

	// a 404 is an HTTPError unless allowed
	_, err = r.RenderURL(ctx, server+"/missing", printOptions)
	var httpErr *pdf.HTTPError
	if errors.As(err, &httpErr) && httpErr.Status == 404 {
		logger.Info("renderer-test: http error reported")
	} else {
		logger.Error("renderer-test: http error not reported", "err", err)
	}

	if err := r.Close(); err != nil {
		logger.Error("renderer-test: close failed", "err", err)
	}
	if _, err := r.RenderURL(ctx, server+"/page", printOptions); errors.Is(err, pdf.ErrClosed) {
		logger.Info("renderer-test: closed")
	} else {
		logger.Error("renderer-test: closed renderer still renders", "err", err)
	}
}
