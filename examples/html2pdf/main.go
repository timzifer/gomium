// Command html2pdf renders a web page or a local HTML file into a PDF with
// the pdf package: it waits until the page is ready - load, network idle,
// web fonts, images - and prints it.
//
//	go run github.com/timzifer/gomium/tools/cefdl -dest ./Release   # once
//	go run ./examples/html2pdf -url https://example.org -out page.pdf
//	go run ./examples/html2pdf -html report/index.html -offline -out report.pdf
//
// With -html the file and everything next to it (its directory, or -assets)
// is served from memory under a URL of its own (gomium.Browser.LoadHTML);
// -offline blocks every other request, as for HTML from untrusted sources.
//
// On macOS CEF starts only out of an application bundle:
//
//	go build -o build/html2pdf ./examples/html2pdf
//	go run ./tools/cefbundle -bin build/html2pdf -cef Release -out build/HTML2PDF.app -agent
//	build/HTML2PDF.app/Contents/MacOS/HTML2PDF -url https://example.org -out page.pdf
//
// The structure is that of examples/osr: runtime binding, the helper-process
// branch, the message pump on the main thread. The rendering runs on another
// goroutine, as the pdf package requires.
package main

import (
	"context"
	"flag"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/timzifer/gomium"
	"github.com/timzifer/gomium/pdf"
)

var work = make(chan gomium.Worker, 16)

func options() []gomium.Option {
	return append(platformOptions(),
		gomium.WithCachePath(filepath.Join(os.TempDir(), "gomium-example-html2pdf")),
		gomium.WithMessagePumpWorker(func(_ int, worker gomium.Worker) {
			select {
			case work <- worker:
			default:
			}
		}),
	)
}

func main() {
	runtime.LockOSThread()

	if err := gomium.LoadLibcef(libcefPath(runtimeDir())); err != nil {
		log.Fatal(err)
	}
	if err := beforeSubprocess(); err != nil {
		log.Fatal(err)
	}
	if gomium.IsSubprocess() {
		if err := gomium.ExecuteSubprocess(options()...); err != nil {
			log.Fatal(err)
		}
		return
	}

	pageURL := flag.String("url", "", "page to render")
	htmlFile := flag.String("html", "", "local HTML file to render (instead of -url)")
	assetsDir := flag.String("assets", "", "directory served next to -html (default: the file's directory)")
	baseURL := flag.String("base", "", "URL the -html document is served at (default "+gomium.DefaultHTMLBaseURL+")")
	offline := flag.Bool("offline", false, "with -html: block every request not served from the assets")
	out := flag.String("out", "out.pdf", "PDF file to write")
	paper := flag.String("paper", "A4", "paper size: A4, A3, A5, Letter or Legal")
	landscape := flag.Bool("landscape", false, "landscape orientation")
	pageNumbers := flag.Bool("page-numbers", false, "footer with page numbers")
	timeout := flag.Duration("timeout", 60*time.Second, "give up after this long")
	flag.Parse()
	if (*pageURL == "") == (*htmlFile == "") {
		log.Fatal("give either -url or -html")
	}

	printOptions, err := printOptionsFor(*paper, *landscape, *pageNumbers)
	if err != nil {
		log.Fatal(err)
	}

	app, err := gomium.New(options()...)
	if err != nil {
		log.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	if err := app.Run(ctx); err != nil {
		_ = app.Close()
		log.Fatal(err)
	}
	afterRun()

	renderer := pdf.NewRenderer(app, pdf.Config{})

	// render off the main thread: the main thread pumps the message loop
	exitCode := 0
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		start := time.Now()
		var (
			doc []byte
			err error
		)
		if *pageURL != "" {
			doc, err = renderer.RenderURL(ctx, *pageURL, pdf.Options{Print: printOptions})
		} else {
			doc, err = renderHTMLFile(ctx, renderer, *htmlFile, *assetsDir, *baseURL, *offline, printOptions)
		}
		if err == nil {
			err = os.WriteFile(*out, doc, 0o644)
		}
		if err != nil {
			log.Print(err)
			exitCode = 1
			return
		}
		log.Printf("wrote %s (%d bytes) in %s", *out, len(doc), time.Since(start).Round(time.Millisecond))
	}()

loop:
	for {
		select {
		case worker := <-work:
			worker()
		case <-finished:
			break loop
		}
	}

	// both pump the message loop while CEF closes the browsers, so they run
	// here, on the cef_initialize thread
	if err := renderer.Close(); err != nil {
		log.Print(err)
	}
	if err := app.Close(); err != nil {
		log.Print(err)
	}
	os.Exit(exitCode)
}

func renderHTMLFile(ctx context.Context, renderer *pdf.Renderer, file, assets, base string, offline bool, print gomium.PdfPrintOptions) ([]byte, error) {
	html, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	if assets == "" {
		assets = filepath.Dir(file)
	}
	if base == "" {
		// keep the file name, so the document's URL matches its place
		// among the assets
		base = gomium.DefaultHTMLBaseURL + filepath.Base(file)
	}
	return renderer.RenderHTML(ctx, string(html), gomium.LoadHTMLOptions{
		BaseURL: base,
		Assets:  os.DirFS(assets),
		Offline: offline,
	}, pdf.Options{Print: print})
}

func printOptionsFor(paper string, landscape, pageNumbers bool) (gomium.PdfPrintOptions, error) {
	sizes := map[string][2]float64{
		"A3":     {gomium.PaperA3Width, gomium.PaperA3Height},
		"A4":     {gomium.PaperA4Width, gomium.PaperA4Height},
		"A5":     {gomium.PaperA5Width, gomium.PaperA5Height},
		"Letter": {gomium.PaperLetterWidth, gomium.PaperLetterHeight},
		"Legal":  {gomium.PaperLegalWidth, gomium.PaperLegalHeight},
	}
	size, ok := sizes[paper]
	if !ok {
		return gomium.PdfPrintOptions{}, &unknownPaperError{paper}
	}
	options := gomium.PdfPrintOptions{
		Landscape:       landscape,
		PrintBackground: true,
		PaperWidth:      size[0],
		PaperHeight:     size[1],
	}
	if pageNumbers {
		options.DisplayHeaderFooter = true
		// an empty header template would print Chromium's default header
		options.HeaderTemplate = "<span></span>"
		options.FooterTemplate = `<div style="font-size:9px;width:100%;text-align:center">` +
			`<span class="pageNumber"></span> / <span class="totalPages"></span></div>`
	}
	return options, nil
}

type unknownPaperError struct{ paper string }

func (e *unknownPaperError) Error() string {
	return "unknown paper size " + e.paper + " (A3, A4, A5, Letter, Legal)"
}

// runtimeDir finds the CEF runtime: $GOMIUM_CEF_DIR, else Release/ next to
// the executable, else Release/ in the working directory.
func runtimeDir() string {
	if dir := os.Getenv("GOMIUM_CEF_DIR"); dir != "" {
		return dir
	}
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Join(filepath.Dir(exe), "Release")
		if _, err := os.Stat(dir); err == nil {
			return dir
		}
	}
	return "Release"
}
