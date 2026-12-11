package cef

import (
	"fmt"
	"io/fs"
	"mime"
	"net/url"
	"path"
	"strings"
)

// LoadHTML serves an HTML document and the files it references from memory
// under a URL of the caller's choice. The document gets that URL as its
// origin, so relative links, fonts, fetch() and CSP behave as on a server -
// unlike LoadString, whose data: URL has an opaque origin, resolves no
// relative path and is limited in size.
//
// The requests are answered inside the browser's resource handling; nothing
// listens on a port. The site stays mounted until the next LoadHTML,
// LoadUrl or LoadString of the browser.

// DefaultHTMLBaseURL is the document URL of LoadHTML without a BaseURL. The
// .invalid top-level domain is reserved and never resolves, so nothing but
// the in-memory site can answer under it.
const DefaultHTMLBaseURL = "https://gomium.invalid/"

// LoadHTMLOptions configure LoadHTML.
type LoadHTMLOptions struct {
	// BaseURL is the URL the document is served at; it must be http or
	// https (a custom scheme only with WithCustomScheme). Relative URLs in
	// the document resolve against it. Empty means DefaultHTMLBaseURL. It
	// may be a real site: only the document itself and the files found in
	// Assets are answered from memory, everything else loads as usual.
	BaseURL string
	// Assets are served relative to the directory of BaseURL: with the
	// base https://x.invalid/report/index.html, the request for
	// https://x.invalid/report/css/site.css reads css/site.css. The media
	// type follows the file extension. nil serves the document only. Any
	// fs.FS works: embed.FS, os.DirFS, fstest.MapFS.
	Assets fs.FS
	// Offline cancels every request the in-memory site does not answer
	// (data:, blob: and about: URLs excepted). Use it for HTML from
	// untrusted sources: the page can reach neither the network nor
	// file:// URLs - no tracking pixels, no requests into the local
	// network.
	Offline bool
}

// htmlSite is the site LoadHTML mounted on a browser.
type htmlSite struct {
	document []byte
	// docURL is the document URL without query and fragment
	docURL *url.URL
	// dir is the path prefix assets are served under, ending in "/"
	dir     string
	assets  fs.FS
	offline bool
}

func newHTMLSite(html string, options LoadHTMLOptions) (*htmlSite, error) {
	base := options.BaseURL
	if base == "" {
		base = DefaultHTMLBaseURL
	}
	u, err := url.Parse(base)
	if err != nil {
		return nil, fmt.Errorf("load html: base url: %w", err)
	}
	if !u.IsAbs() || u.Host == "" {
		return nil, fmt.Errorf("load html: base url %q is not absolute", base)
	}
	if u.Scheme == "file" || u.Scheme == "data" {
		return nil, fmt.Errorf("load html: base url scheme %q cannot be served", u.Scheme)
	}
	doc := *u
	doc.RawQuery, doc.Fragment, doc.RawFragment = "", "", ""
	if doc.Path == "" {
		doc.Path = "/"
	}
	doc.RawPath = ""

	return &htmlSite{
		document: []byte(html),
		docURL:   &doc,
		dir:      doc.Path[:strings.LastIndex(doc.Path, "/")+1],
		assets:   options.Assets,
		offline:  options.Offline,
	}, nil
}

// sameOrigin reports whether u is on the site's scheme and host.
func (s *htmlSite) sameOrigin(u *url.URL) bool {
	return strings.EqualFold(u.Scheme, s.docURL.Scheme) && strings.EqualFold(u.Host, s.docURL.Host)
}

// serve returns the content function for u, nil if the site has nothing
// for it.
func (s *htmlSite) serve(u *url.URL, method string) ResourceContentFn {
	if u == nil || !s.sameOrigin(u) {
		return nil
	}
	if method != "" && method != "GET" && method != "HEAD" {
		return nil
	}

	if u.Path == s.docURL.Path || (u.Path == "" && s.docURL.Path == "/") {
		document := s.document
		return func() *ResourceContent {
			return &ResourceContent{Data: document, MimeType: "text/html; charset=utf-8"}
		}
	}

	name, ok := s.assetName(u.Path)
	if !ok {
		return nil
	}
	info, err := fs.Stat(s.assets, name)
	if err != nil || info.IsDir() {
		return nil
	}
	assets := s.assets
	return func() *ResourceContent {
		data, err := fs.ReadFile(assets, name)
		if err != nil {
			return &ResourceContent{Status: 500, MimeType: "text/plain", Data: []byte(err.Error())}
		}
		return &ResourceContent{Data: data, MimeType: mimeTypeOf(name)}
	}
}

// assetName maps a request path to a name in Assets.
func (s *htmlSite) assetName(requestPath string) (string, bool) {
	if s.assets == nil || !strings.HasPrefix(requestPath, s.dir) {
		return "", false
	}
	name := strings.TrimPrefix(requestPath, s.dir)
	// url.URL.Path is already unescaped; path.Clean folds "a/../b", and a
	// name that still climbs out is not valid for fs.FS
	name = path.Clean(name)
	if name == "." || !fs.ValidPath(name) {
		return "", false
	}
	return name, true
}

// allows reports whether an Offline site lets the request through.
func (s *htmlSite) allows(u *url.URL, method string) bool {
	if !s.offline {
		return true
	}
	if u == nil {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "data", "blob", "about":
		return true
	}
	return s.serve(u, method) != nil
}

// extraMimeTypes covers what mime.TypeByExtension does not know everywhere.
var extraMimeTypes = map[string]string{
	".css":   "text/css; charset=utf-8",
	".js":    "text/javascript; charset=utf-8",
	".mjs":   "text/javascript; charset=utf-8",
	".json":  "application/json",
	".svg":   "image/svg+xml",
	".woff":  "font/woff",
	".woff2": "font/woff2",
	".ttf":   "font/ttf",
	".otf":   "font/otf",
	".ico":   "image/x-icon",
	".html":  "text/html; charset=utf-8",
	".htm":   "text/html; charset=utf-8",
}

func mimeTypeOf(name string) string {
	ext := strings.ToLower(path.Ext(name))
	if t, ok := extraMimeTypes[ext]; ok {
		return t
	}
	if t := mime.TypeByExtension(ext); t != "" {
		return t
	}
	return "application/octet-stream"
}

func (b *browser) LoadHTML(html string, options LoadHTMLOptions) error {
	site, err := newHTMLSite(html, options)
	if err != nil {
		return err
	}
	b.Lock()
	alive := b.ptr != nil
	b.Unlock()
	if !alive {
		return &BrowserNotInitialized{}
	}
	b.site.Store(site)
	b.loadUrl(site.docURL.String())
	return nil
}

// htmlSiteOf returns the site mounted on a browser, nil if none.
func htmlSiteOf(instance Browser) *htmlSite {
	if b, ok := instance.(*browser); ok && b != nil {
		return b.site.Load()
	}
	return nil
}
