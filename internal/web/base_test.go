package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// Behind a reverse proxy at /mise, every URL the app hands the browser must
// carry the prefix, or a click leaves the app (lands on the proxy's root).
func TestBasePrefix(t *testing.T) {
	db, ids := mkFixture(t)
	srv, err := New(db)
	if err != nil {
		t.Fatal(err)
	}
	srv.SetBase("/mise/")
	h := srv.Handler()
	frame := strconv.FormatInt(ids["frame"], 10)

	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec
	}

	// Both proxy styles route: prefix forwarded, and prefix stripped.
	for _, p := range []string{"/mise/assemblies/" + frame, "/assemblies/" + frame, "/mise", "/mise/"} {
		if rec := get(p); rec.Code != http.StatusOK {
			t.Errorf("GET %s: status %d", p, rec.Code)
		}
	}

	// No root-relative URL in any page escapes the prefix.
	bad := regexp.MustCompile(`(?:href|src|action|environment-image)="/([^"]*)"`)
	pages := []string{"/", "/parts", "/parts/new", "/parts/naming", "/assemblies", "/assemblies/new",
		"/assemblies/" + frame, "/assemblies/" + frame + "?edit=1", "/manuals/" + frame,
		"/manuals/" + frame + "?edit=1", "/gather/" + frame, "/builds", "/ibom/import"}
	for _, p := range pages {
		rec := get("/mise" + p)
		if rec.Code != http.StatusOK {
			t.Errorf("GET /mise%s: status %d", p, rec.Code)
			continue
		}
		for _, m := range bad.FindAllStringSubmatch(rec.Body.String(), -1) {
			if !strings.HasPrefix(m[1], "mise/") && m[1] != "mise" && !strings.HasPrefix(m[1], "/") {
				t.Errorf("%s: unprefixed URL %q", p, m[0])
			}
		}
	}

	// Redirects after a POST stay under the prefix.
	form := url.Values{"_action": {"add_part"}, "part_id": {strconv.FormatInt(ids["bolt"], 10)}, "qty": {"1"}}
	req := httptest.NewRequest(http.MethodPost, "/mise/assemblies/"+frame, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, "/mise/assemblies/") {
		t.Errorf("redirect to %q, want /mise/assemblies/…", loc)
	}
}

// Without a prefix nothing changes: links stay root-relative.
func TestNoBasePrefix(t *testing.T) {
	db, _ := mkFixture(t)
	srv, _ := New(db)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/parts", nil))
	if !strings.Contains(rec.Body.String(), `href="/assemblies"`) {
		t.Error("root mount: nav link should be /assemblies")
	}
}
