package cef

import (
	"net/url"
	"testing"
	"testing/fstest"
)

func siteURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func testSite(t *testing.T, base string, offline bool) *htmlSite {
	t.Helper()
	site, err := newHTMLSite("<p>doc</p>", LoadHTMLOptions{
		BaseURL: base,
		Offline: offline,
		Assets: fstest.MapFS{
			"css/site.css":     {Data: []byte("body{}")},
			"fonts/x.woff2":    {Data: []byte("woff")},
			"img/a b.png":      {Data: []byte("png")},
			"sub/nested/x.txt": {Data: []byte("x")},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return site
}

func TestHTMLSiteServes(t *testing.T) {
	site := testSite(t, "https://example.com/reports/q3.html?x=1#top", false)

	cases := []struct {
		url, method string
		want        string // "" = not served
		mime        string
	}{
		{"https://example.com/reports/q3.html", "GET", "<p>doc</p>", "text/html; charset=utf-8"},
		{"https://example.com/reports/q3.html?cache=2", "GET", "<p>doc</p>", "text/html; charset=utf-8"},
		{"https://EXAMPLE.com/reports/css/site.css", "GET", "body{}", "text/css; charset=utf-8"},
		{"https://example.com/reports/fonts/x.woff2", "", "woff", "font/woff2"},
		{"https://example.com/reports/img/a%20b.png", "GET", "png", "image/png"},
		{"https://example.com/reports/sub/../css/site.css", "GET", "body{}", "text/css; charset=utf-8"},
		{"https://example.com/reports/missing.css", "GET", "", ""},
		{"https://example.com/css/site.css", "GET", "", ""},             // outside the directory
		{"https://example.com/reports/../../etc/passwd", "GET", "", ""}, // climbs out
		{"http://example.com/reports/css/site.css", "GET", "", ""},      // other scheme
		{"https://other.com/reports/css/site.css", "GET", "", ""},       // other host
		{"https://example.com/reports/css/site.css", "POST", "", ""},    // not GET/HEAD
		{"https://example.com/reports/sub", "GET", "", ""},              // a directory
	}
	for _, c := range cases {
		fn := site.serve(siteURL(t, c.url), c.method)
		if c.want == "" {
			if fn != nil {
				t.Errorf("%s %s: served, want not served", c.method, c.url)
			}
			continue
		}
		if fn == nil {
			t.Errorf("%s %s: not served", c.method, c.url)
			continue
		}
		content := fn()
		if string(content.Data) != c.want || content.MimeType != c.mime {
			t.Errorf("%s %s: got %q (%s), want %q (%s)", c.method, c.url, content.Data, content.MimeType, c.want, c.mime)
		}
	}
}

func TestHTMLSiteDefaultBase(t *testing.T) {
	site := testSite(t, "", false)
	for _, u := range []string{"https://gomium.invalid/", "https://gomium.invalid"} {
		if site.serve(siteURL(t, u), "GET") == nil {
			t.Errorf("%s: document not served", u)
		}
	}
	if site.serve(siteURL(t, "https://gomium.invalid/css/site.css"), "GET") == nil {
		t.Error("asset under the default base not served")
	}
}

func TestHTMLSiteOffline(t *testing.T) {
	site := testSite(t, "", true)
	for _, c := range []struct {
		url  string
		want bool
	}{
		{"https://gomium.invalid/", true},
		{"https://gomium.invalid/css/site.css", true},
		{"data:image/png;base64,AAAA", true},
		{"blob:https://gomium.invalid/1234", true},
		{"about:blank", true},
		{"https://gomium.invalid/missing.css", false},
		{"https://tracker.example/pixel.gif", false},
		{"http://192.168.0.1/admin", false},
		{"file:///etc/passwd", false},
	} {
		if got := site.allows(siteURL(t, c.url), "GET"); got != c.want {
			t.Errorf("%s: allows = %v, want %v", c.url, got, c.want)
		}
	}
	if !testSite(t, "", false).allows(siteURL(t, "https://tracker.example/"), "GET") {
		t.Error("online site blocks")
	}
}

func TestHTMLSiteBadBase(t *testing.T) {
	for _, base := range []string{"relative/path.html", "file:///tmp/x.html", "data:text/html,x", "https://"} {
		if _, err := newHTMLSite("", LoadHTMLOptions{BaseURL: base}); err == nil {
			t.Errorf("%q: accepted", base)
		}
	}
}

func TestHTMLSiteWithoutAssets(t *testing.T) {
	site, err := newHTMLSite("x", LoadHTMLOptions{BaseURL: "https://example.com/"})
	if err != nil {
		t.Fatal(err)
	}
	if site.serve(siteURL(t, "https://example.com/style.css"), "GET") != nil {
		t.Error("served an asset without Assets")
	}
}
