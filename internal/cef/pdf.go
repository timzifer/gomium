package cef

/*
#include <string.h>
#include "browser_bridge.h"
*/
import "C"
import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"
	"unsafe"
)

// PdfMarginType selects the page margins of a PDF print.
type PdfMarginType int

const (
	// PdfMarginDefault keeps Chromium's default margins of 1 cm (~0.4 in).
	PdfMarginDefault PdfMarginType = C.PDF_PRINT_MARGIN_DEFAULT
	// PdfMarginNone prints without margins.
	PdfMarginNone PdfMarginType = C.PDF_PRINT_MARGIN_NONE
	// PdfMarginCustom uses MarginTop, MarginRight, MarginBottom and
	// MarginLeft of PdfPrintOptions.
	PdfMarginCustom PdfMarginType = C.PDF_PRINT_MARGIN_CUSTOM
)

// Paper sizes in inches, for PdfPrintOptions.PaperWidth and PaperHeight
// (portrait; set Landscape to turn the page).
const (
	PaperA3Width     = 11.69
	PaperA3Height    = 16.54
	PaperA4Width     = 8.27
	PaperA4Height    = 11.69
	PaperA5Width     = 5.83
	PaperA5Height    = 8.27
	PaperLetterWidth = 8.5
	// PaperLetterHeight - Letter is Chromium's default paper size.
	PaperLetterHeight = 11.0
	PaperLegalWidth   = 8.5
	PaperLegalHeight  = 14.0
)

// PdfPrintOptions are the settings of a PDF print. They match the parameters
// of the DevTools method Page.printToPDF; the zero value keeps Chromium's
// defaults (portrait Letter, default margins, scale 1, no header or footer).
// Lengths are in inches.
type PdfPrintOptions struct {
	// Landscape prints in landscape instead of portrait orientation.
	Landscape bool
	// PrintBackground prints background colours and images.
	PrintBackground bool

	// Scale scales the page content, e.g. 0.5 for 50 %. Zero or less
	// means 1.0. Chromium accepts 0.1 to 2.
	Scale float64

	// PaperWidth and PaperHeight set the paper size; if either is zero or
	// less, the paper is Letter (8.5 x 11 in). See the Paper* constants.
	PaperWidth  float64
	PaperHeight float64
	// PreferCSSPageSize lets a CSS @page size rule win over the paper
	// size. Without it the content is scaled to fit the paper.
	PreferCSSPageSize bool

	// MarginType selects the margins; the four Margin* values are only
	// used with PdfMarginCustom.
	MarginType   PdfMarginType
	MarginTop    float64
	MarginRight  float64
	MarginBottom float64
	MarginLeft   float64

	// PageRanges selects the pages to print, one-based, e.g. "1-5, 8,
	// 11-13". Empty prints every page. Pages beyond the end are ignored; a
	// selection that leaves no page, or a range whose start lies after its
	// end, fails the print.
	PageRanges string

	// DisplayHeaderFooter prints HeaderTemplate and FooterTemplate.
	DisplayHeaderFooter bool
	// HeaderTemplate and FooterTemplate are HTML snippets for the page
	// header and footer. Elements with the classes date, title, url,
	// pageNumber and totalPages get the respective value, e.g.
	// `<span class="pageNumber"></span> / <span class="totalPages"></span>`.
	// The templates do not inherit the page's styles; give them their own
	// font-size, Chromium's default is tiny. An empty template with
	// DisplayHeaderFooter prints Chromium's default (date and title, or
	// URL and page number).
	HeaderTemplate string
	FooterTemplate string

	// GenerateTaggedPDF produces a tagged (accessible) PDF.
	GenerateTaggedPDF bool
	// GenerateDocumentOutline adds an outline (bookmarks) built from the
	// page's headings.
	GenerateDocumentOutline bool
}

var (
	// ErrPdfPrintFailed: CEF reported that the PDF could not be written -
	// an invalid PageRanges, an unwritable path, or a page that could not
	// be printed. CEF gives no further detail.
	ErrPdfPrintFailed = errors.New("pdf print failed")
	// ErrPdfPrintAborted: CEF dropped the print without an answer, usually
	// because the browser closed while it was running.
	ErrPdfPrintAborted = errors.New("pdf print aborted")
)

// pdfPrintTimeout bounds PrintToPdf, which takes no context.
const pdfPrintTimeout = 30 * time.Second

// pdfJob is one print in flight, keyed by its cef_pdf_print_callback_t.
type pdfJob struct {
	// done receives the result; it is closed when the callback struct is
	// released without having been called. Buffered, so CEF never blocks.
	done chan bool
	// abandoned is set (under pdfPendingLock) when the waiter gave up
	// before CEF answered. It runs instead of the delivery, once CEF has
	// finished with the file - e.g. to remove a temporary file that CEF
	// would otherwise still write after its removal.
	abandoned func()
}

var (
	pdfPendingLock sync.Mutex
	pdfPending     = make(map[unsafe.Pointer]*pdfJob)
)

//export goPdfPrintFinished
func goPdfPrintFinished(self unsafe.Pointer, ok C.int) {
	pdfPendingLock.Lock()
	job, found := pdfPending[self]
	delete(pdfPending, self)
	pdfPendingLock.Unlock()

	if !found {
		return
	}
	if job.abandoned != nil {
		// this runs on the CEF UI thread: keep it off
		go job.abandoned()
		return
	}
	job.done <- ok != 0
}

// forgetPdfPending unblocks a waiter whose callback struct is destroyed
// without ever having been called. Called from goMemoryRelease; a no-op for
// unrelated pointers.
func forgetPdfPending(it unsafe.Pointer) {
	pdfPendingLock.Lock()
	job, found := pdfPending[it]
	delete(pdfPending, it)
	pdfPendingLock.Unlock()

	if !found {
		return
	}
	if job.abandoned != nil {
		go job.abandoned()
		return
	}
	close(job.done)
}

// abandonPdfJob hands a print the waiter no longer waits for over to
// cleanup (which may be nil). If CEF already answered, cleanup runs now.
func abandonPdfJob(key unsafe.Pointer, cleanup func()) {
	if cleanup == nil {
		cleanup = func() {}
	}
	pdfPendingLock.Lock()
	job, pending := pdfPending[key]
	if pending {
		job.abandoned = cleanup
	}
	pdfPendingLock.Unlock()

	if !pending {
		cleanup()
	}
}

// fillPdfPrintSettings writes options into settings. The strings it sets are
// owned by settings; free them with clearPdfPrintSettings.
func fillPdfPrintSettings(settings *C.cef_pdf_print_settings_t, options PdfPrintOptions) {
	*settings = C.cef_pdf_print_settings_t{}
	settings.size = C.sizeof_cef_pdf_print_settings_t
	settings.landscape = cBool(options.Landscape)
	settings.print_background = cBool(options.PrintBackground)
	settings.scale = C.double(options.Scale)
	settings.paper_width = C.double(options.PaperWidth)
	settings.paper_height = C.double(options.PaperHeight)
	settings.prefer_css_page_size = cBool(options.PreferCSSPageSize)
	settings.margin_type = C.cef_pdf_print_margin_type_t(options.MarginType)
	settings.margin_top = C.double(options.MarginTop)
	settings.margin_right = C.double(options.MarginRight)
	settings.margin_bottom = C.double(options.MarginBottom)
	settings.margin_left = C.double(options.MarginLeft)
	settings.display_header_footer = cBool(options.DisplayHeaderFooter)
	settings.generate_tagged_pdf = cBool(options.GenerateTaggedPDF)
	settings.generate_document_outline = cBool(options.GenerateDocumentOutline)

	if options.PageRanges != "" {
		cefStringInto(&settings.page_ranges, options.PageRanges)
	}
	if options.HeaderTemplate != "" {
		cefStringInto(&settings.header_template, options.HeaderTemplate)
	}
	if options.FooterTemplate != "" {
		cefStringInto(&settings.footer_template, options.FooterTemplate)
	}
}

func clearPdfPrintSettings(settings *C.cef_pdf_print_settings_t) {
	C.cef_string_clear(&settings.page_ranges)
	C.cef_string_clear(&settings.header_template)
	C.cef_string_clear(&settings.footer_template)
}

// validate rejects options CEF would silently replace or misread.
func (o PdfPrintOptions) validate() error {
	switch o.MarginType {
	case PdfMarginDefault, PdfMarginNone, PdfMarginCustom:
	default:
		return fmt.Errorf("pdf print: unknown margin type %d", o.MarginType)
	}
	if o.MarginType == PdfMarginCustom &&
		(o.MarginTop < 0 || o.MarginRight < 0 || o.MarginBottom < 0 || o.MarginLeft < 0) {
		return errors.New("pdf print: negative margin")
	}
	return nil
}

// PrintToPdf renders the current page into the PDF file at path and blocks
// until the file is written, for at most 30 seconds.
func (b *browser) PrintToPdf(path string, options PdfPrintOptions) error {
	ctx, cancel := context.WithTimeout(context.Background(), pdfPrintTimeout)
	defer cancel()
	_, err := b.printToPdf(ctx, path, options, nil)
	if errors.Is(err, context.DeadlineExceeded) {
		return errors.New("timed out waiting for the pdf print")
	}
	return err
}

// PrintToPdfContext renders the current page into the PDF file at path and
// blocks until the file is written or ctx ends.
func (b *browser) PrintToPdfContext(ctx context.Context, path string, options PdfPrintOptions) error {
	_, err := b.printToPdf(ctx, path, options, nil)
	return err
}

// PrintToPdfBytes renders the current page into a PDF and returns it. CEF
// only prints to files, so the PDF goes through a temporary file in
// os.TempDir, which is removed again - also when ctx ends first, then as
// soon as CEF has finished writing it.
func (b *browser) PrintToPdfBytes(ctx context.Context, options PdfPrintOptions) ([]byte, error) {
	f, err := os.CreateTemp("", "gomium-*.pdf")
	if err != nil {
		return nil, fmt.Errorf("pdf print: %w", err)
	}
	path := f.Name()
	_ = f.Close()

	remove := func() { _ = os.Remove(path) }

	abandoned, err := b.printToPdf(ctx, path, options, remove)
	if !abandoned {
		// otherwise the abandoned job removes the file once CEF is done
		defer remove()
	}
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("pdf print: %w", err)
	}
	return data, nil
}

// printToPdf runs one print. If ctx ends before CEF answered, it returns
// abandoned = true, and onAbandon runs once CEF has finished (or dropped)
// the print; on every other return onAbandon never runs.
func (b *browser) printToPdf(ctx context.Context, path string, options PdfPrintOptions, onAbandon func()) (abandoned bool, err error) {
	if err := options.validate(); err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}

	ptr := b.retainPtr()
	if ptr == nil {
		return false, &BrowserNotInitialized{}
	}
	defer releaseBase(unsafe.Pointer(ptr))

	callback := C.cPdfPrintCallbackCreate()
	key := unsafe.Pointer(callback)
	job := &pdfJob{done: make(chan bool, 1)}
	pdfPendingLock.Lock()
	pdfPending[key] = job
	pdfPendingLock.Unlock()

	cPath := cefString(path)
	defer cefStringFree(cPath)

	settings := (*C.cef_pdf_print_settings_t)(C.calloc(1, C.sizeof_cef_pdf_print_settings_t))
	fillPdfPrintSettings(settings, options)

	// print_to_pdf copies the settings and consumes the callback reference
	C.cBridgeBrowserPrintToPdf(ptr, cPath, settings, callback)
	clearPdfPrintSettings(settings)
	C.free(unsafe.Pointer(settings))

	// on_pdf_print_finished runs on the UI thread (see uiWaitPump)
	uw := beginUIWait()
	defer uw.stop()

	for {
		select {
		case ok, delivered := <-job.done:
			if !delivered {
				return false, ErrPdfPrintAborted
			}
			if !ok {
				return false, ErrPdfPrintFailed
			}
			return false, nil
		case <-uw.tick():
			uw.run()
		case <-ctx.Done():
			abandonPdfJob(key, onAbandon)
			return true, ctx.Err()
		}
	}
}
