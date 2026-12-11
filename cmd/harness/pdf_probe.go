package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	gomium "github.com/timzifer/gomium"
)

// GOMIUM_PDF_TEST=1: exercises the PDF print - every option, the in-memory
// variant, a failing print, an abandoned one - and compares it with the
// DevTools method Page.printToPDF.

func pdfProbeEnabled() bool { return os.Getenv("GOMIUM_PDF_TEST") != "" }

// pdfProbeDevTools holds the DevTools session of the probe browser.
var pdfProbeDevTools atomic.Value // gomium.DevTools

func pdfProbeOptions() []gomium.ClientOption {
	return []gomium.ClientOption{
		gomium.WithDevTools(func(_ gomium.Browser, dt gomium.DevTools) {
			pdfProbeDevTools.Store(dt)
		}),
	}
}

// pdfProbeOutput is where the probe leaves its PDFs for a look by hand;
// refdebug.sh creates shots/.
const pdfProbeOutput = "shots"

func runPdfProbe(logger *slog.Logger, br gomium.Browser) {
	time.Sleep(4 * time.Second)

	options := gomium.PdfPrintOptions{
		PrintBackground:         true,
		PaperWidth:              gomium.PaperA4Width,
		PaperHeight:             gomium.PaperA4Height,
		MarginType:              gomium.PdfMarginCustom,
		MarginTop:               0.8,
		MarginRight:             0.5,
		MarginBottom:            0.8,
		MarginLeft:              0.5,
		DisplayHeaderFooter:     true,
		HeaderTemplate:          `<div style="font-size:9px;width:100%;text-align:center"><span class="title"></span></div>`,
		FooterTemplate:          `<div style="font-size:9px;width:100%;text-align:center"><span class="pageNumber"></span> / <span class="totalPages"></span></div>`,
		GenerateTaggedPDF:       true,
		GenerateDocumentOutline: true,
	}

	// 1. in memory
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	data, err := br.PrintToPdfBytes(ctx, options)
	cancel()
	switch {
	case err != nil:
		logger.Error("pdf-test: bytes failed", "err", err)
	case !bytes.HasPrefix(data, []byte("%PDF-")):
		logger.Error("pdf-test: bytes are no pdf", "size", len(data))
	default:
		logger.Info("pdf-test: bytes ok", "size", len(data))
	}

	// 2. to a file, landscape, scaled
	_ = os.MkdirAll(pdfProbeOutput, 0o755)
	path := filepath.Join(pdfProbeOutput, "pdf-test.pdf")
	landscape := options
	landscape.Landscape = true
	landscape.Scale = 0.8
	ctx, cancel = context.WithTimeout(context.Background(), 20*time.Second)
	err = br.PrintToPdfContext(ctx, path, landscape)
	cancel()
	if err != nil {
		logger.Error("pdf-test: file failed", "err", err)
	} else if info, statErr := os.Stat(path); statErr != nil || info.Size() == 0 {
		logger.Error("pdf-test: file missing or empty", "err", statErr)
	} else {
		logger.Info("pdf-test: file ok", "path", path, "size", info.Size())
	}

	// 3. a range whose start lies after its end must fail
	bad := gomium.PdfPrintOptions{PageRanges: "3-1"}
	ctx, cancel = context.WithTimeout(context.Background(), 20*time.Second)
	_, err = br.PrintToPdfBytes(ctx, bad)
	cancel()
	if errors.Is(err, gomium.ErrPdfPrintFailed) {
		logger.Info("pdf-test: invalid range rejected")
	} else {
		logger.Error("pdf-test: invalid range not rejected", "err", err)
	}

	// 4. abandoned print: the temp file must be gone once CEF is done
	before := pdfTempFiles()
	ctx, cancel = context.WithTimeout(context.Background(), time.Millisecond)
	_, err = br.PrintToPdfBytes(ctx, gomium.PdfPrintOptions{})
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		logger.Error("pdf-test: abandoned print did not time out", "err", err)
	} else {
		time.Sleep(3 * time.Second)
		if leaked := pdfTempFiles() - before; leaked > 0 {
			logger.Error("pdf-test: abandoned print left temp files", "count", leaked)
		} else {
			logger.Info("pdf-test: abandoned temp file removed")
		}
	}

	// 5. the DevTools route, for comparison
	dt, _ := pdfProbeDevTools.Load().(gomium.DevTools)
	if dt == nil {
		logger.Error("pdf-test: no devtools session")
		return
	}
	ctx, cancel = context.WithTimeout(context.Background(), 20*time.Second)
	raw, err := dt.Call(ctx, "Page.printToPDF", map[string]any{
		"printBackground": true,
		"paperWidth":      gomium.PaperA4Width,
		"paperHeight":     gomium.PaperA4Height,
	})
	cancel()
	if err != nil {
		logger.Error("pdf-test: devtools printToPDF failed", "err", err)
		return
	}
	var result struct {
		Data string `json:"data"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		logger.Error("pdf-test: devtools printToPDF answer unreadable", "err", err)
		return
	}
	pdf, err := base64.StdEncoding.DecodeString(result.Data)
	if err != nil || !bytes.HasPrefix(pdf, []byte("%PDF-")) {
		logger.Error("pdf-test: devtools printToPDF returned no pdf", "err", err, "size", len(pdf))
		return
	}
	logger.Info("pdf-test: devtools printToPDF ok", "size", len(pdf))
}

func pdfTempFiles() int {
	matches, _ := filepath.Glob(filepath.Join(os.TempDir(), "gomium-*.pdf"))
	return len(matches)
}
