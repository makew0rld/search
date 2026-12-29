package sources

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"
)

func TestNormalizeURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://example.com":                   "https://example.com/",
		"https://example.com/a?b=c#d":           "https://example.com/a?b=c",
		"https://www.reddit.com/r/golang":       "https://old.reddit.com/r/golang",
		"https://medium.com/@user/title-123abc": "https://medium.com/@user/title-123abc",
		"https://example.social/@user":          "https://example.social/@user",
		"mailto:a@example.com":                  "",
		"javascript:alert(1)":                   "",
		"/relative":                             "",
	} {
		got, ok := NormalizeURL(in)
		if got != want || ok != (want != "") {
			t.Errorf("NormalizeURL(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
}

const archiveName = "example.social.user.me.json"

// setup makes an archive folder with two posts, and a fake mastodon-archive
// that runs the given shell script.
func setup(t *testing.T, script string) *Mastodon {
	t.Helper()
	dir := t.TempDir()
	write := func(name, data string, mode os.FileMode) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), mode); err != nil {
			t.Fatal(err)
		}
	}
	write(archiveName, `{"statuses": [
		{"id": 2, "url": "https://example.social/@me/2", "visibility": "public", "created_at": "2025-01-02T00:00:00+00:00", "account": {"acct": "me"},
		 "content": "<p>one<br>two <a href=\"https://example.social/tags/x\" class=\"mention hashtag\">#x</a></p><p><a href=\"https://a.example/1\">a</a> <a href=\"https://b.example/#frag\">b</a></p>",
		 "card": {"url": "https://b.example/", "title": "B title", "description": "B desc"}},
		{"id": "1", "url": "https://example.social/@me/1", "visibility": "direct", "created_at": "2025-01-01T00:00:00+00:00", "content": "<a href=\"https://secret.example/\">s</a>"}
	], "bookmarks": []}`, 0o644)
	write("example.social.client.secret", "x", 0o600)
	write("example.social.user.me.secret", "x", 0o600)
	write("fake", "#!/bin/sh\n"+script, 0o755)
	return &Mastodon{Command: filepath.Join(dir, "fake"), Dir: dir, Account: "me@example.social"}
}

func statusCount(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var a struct{ Statuses []any }
	if err := json.Unmarshal(data, &a); err != nil {
		t.Fatal(err)
	}
	return len(a.Statuses)
}

func TestMastodonParse(t *testing.T) {
	m := setup(t, "exit 0")
	res, err := m.Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Links) != 2 {
		t.Fatalf("got links %+v", res.Links)
	}
	if l := res.Links[1]; l.URL != "https://b.example/" || l.Title != "B title" || res.Links[0].Title != "" {
		t.Errorf("preview on the wrong link: %+v", res.Links)
	}

	m.IncludePrivate = true
	if res, _ = m.Fetch(context.Background()); len(res.Links) != 3 {
		t.Errorf("private: got links %+v", res.Links)
	}
}

func TestMastodonUpdate(t *testing.T) {
	m := setup(t, `sed -i 's/"statuses": \[/"statuses": [{"id": 3},/' `+archiveName)
	if _, err := m.Fetch(context.Background()); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(m.Dir, archiveName)
	if n := statusCount(t, path); n != 3 {
		t.Errorf("archive has %d statuses, want 3", n)
	}
	if left, _ := filepath.Glob(filepath.Join(m.Dir, ".update-*")); len(left) > 0 {
		t.Errorf("temporary files left behind: %v", left)
	}
}

// Whatever mastodon-archive does wrong, the archive must be left as it was.
func TestMastodonUpdateKeepsArchive(t *testing.T) {
	for name, script := range map[string]string{
		"posts missing": `echo '{"statuses": [{"id": 2}, {"id": 3}]}' > ` + archiveName,
		"post changed":  `sed -i 's/one<br>two//' ` + archiveName,
		"truncated":     `echo '{"statuses": [' > ` + archiveName,
		"deleted":       `rm ` + archiveName,
		"failed":        `echo > ` + archiveName + `; exit 1`,
	} {
		t.Run(name, func(t *testing.T) {
			m := setup(t, script)
			path := filepath.Join(m.Dir, archiveName)
			before, _ := os.ReadFile(path)
			res, err := m.Fetch(context.Background())
			if err == nil {
				t.Error("expected an error")
			}
			if res == nil || len(res.Links) != 2 {
				t.Error("existing archive should still be used")
			}
			if after, _ := os.ReadFile(path); string(after) != string(before) {
				t.Error("archive changed")
			}
		})
	}
}

func TestWebsite(t *testing.T) {
	pages := map[string]string{
		"/blog/":  `<a href="/blog/1">1</a> <a href="/about">about</a>`,
		"/blog/1": `<a href="https://a.example/x#y">x</a> <a href="./">up</a>`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(pages[r.URL.Path]))
	}))
	defer srv.Close()

	w := &Website{Seeds: []string{srv.URL + "/blog/"}, Pages: regexp.MustCompile("/blog/.")}
	res, err := w.Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.Refresh, []string{srv.URL + "/blog/1"}) {
		t.Errorf("refresh = %v", res.Refresh)
	}
	var links []string
	for _, l := range res.Links {
		links = append(links, l.URL)
	}
	if want := []string{srv.URL + "/blog/1", "https://a.example/x", srv.URL + "/blog/"}; !slices.Equal(links, want) {
		t.Errorf("links = %v, want %v", links, want)
	}
}
