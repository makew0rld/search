package database

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func open(t *testing.T) (*DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sub", "test.db")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d, path
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func search(t *testing.T, d *DB, query, source string, want ...string) []*Page {
	t.Helper()
	pages, err := d.Search(query, source)
	must(t, err)
	got := map[string]bool{}
	for _, p := range pages {
		got[p.URL] = true
	}
	if len(got) != len(want) {
		t.Fatalf("search %q %q: got %v, want %v", query, source, got, want)
	}
	for _, url := range want {
		if !got[url] {
			t.Fatalf("search %q %q: got %v, want %v", query, source, got, want)
		}
	}
	return pages
}

func pending(t *testing.T, d *DB, want int) {
	t.Helper()
	urls, err := d.PendingURLs()
	must(t, err)
	if len(urls) != want {
		t.Fatalf("pending = %v, want %d", urls, want)
	}
}

func TestSourcesAndRedirects(t *testing.T) {
	d, path := open(t)
	must(t, d.AddLinks("mastodon", []Link{{URL: "https://a/", FoundIn: "https://m/1"}}))
	must(t, d.AddLinks("bookmarks", []Link{{URL: "https://b/", Title: "Saved title"}}))
	pending(t, d, 2)

	must(t, d.AddCrawled(&CrawledPage{URL: "https://a/", FinalURL: "https://b/", Title: "B", Body: "apples"}, false))
	must(t, d.AddCrawled(&CrawledPage{URL: "https://b/", FinalURL: "https://b/", Title: "parked", Body: "domain"}, false))
	must(t, d.ApplyPreviews())
	pending(t, d, 0)

	// The server opens the database separately
	ro, err := OpenReadOnly(path)
	must(t, err)
	defer ro.Close()
	search(t, ro, "apples", "", "https://b/")
	search(t, ro, "parked", "")
	pages := search(t, ro, "saved", "mastodon", "https://b/")
	if l := pages[0].Labels; len(l) != 2 || l[1] != (Label{"mastodon", "https://m/1"}) {
		t.Errorf("labels = %v", l)
	}
	search(t, ro, "saved", "website")

	must(t, d.AddCrawled(&CrawledPage{URL: "https://b/", FinalURL: "https://b/", Title: "new", Body: "pears"}, true))
	search(t, ro, "pears", "", "https://b/")
	search(t, ro, "apples", "")

	// A later failure keeps the content
	must(t, d.AddFailure("https://b/", errors.New("Not Found")))
	must(t, d.ApplyPreviews())
	pending(t, d, 0)
	search(t, ro, "pears", "", "https://b/")
}

func TestFailures(t *testing.T) {
	d, _ := open(t)
	must(t, d.AddLinks("mastodon", []Link{{URL: "https://a/", Title: "Card", Description: "about foxes"}}))
	for i := range maxAttempts {
		pending(t, d, 1)
		must(t, d.AddFailure("https://a/", errors.New("Forbidden")))
		must(t, d.ApplyPreviews())
		if p := search(t, d, "foxes", "mastodon", "https://a/"); !p[0].PreviewOnly || p[0].Title != "Card" {
			t.Errorf("attempt %d: %+v", i, p[0])
		}
	}
	pending(t, d, 0)

	// Success replaces the preview, even after a redirect
	must(t, d.AddCrawled(&CrawledPage{URL: "https://a/", FinalURL: "https://a/x", Title: "Real", Body: "text"}, false))
	must(t, d.ApplyPreviews())
	if p := search(t, d, "foxes", "", "https://a/x"); p[0].PreviewOnly || p[0].Title != "Real" {
		t.Errorf("%+v", p[0])
	}
}

func TestCheckpoint(t *testing.T) {
	d, path := open(t)
	must(t, d.AddCrawled(&CrawledPage{URL: "https://a/", FinalURL: "https://a/", Body: "apples"}, false))
	ro, err := OpenReadOnly(path)
	must(t, err)
	defer ro.Close()
	must(t, d.AddCrawled(&CrawledPage{URL: "https://b/", FinalURL: "https://b/", Body: "pears"}, false))
	search(t, ro, "apples", "", "https://a/")
	must(t, d.Checkpoint())
	if info, err := os.Stat(path + "-wal"); err != nil || info.Size() != 0 {
		t.Errorf("WAL not emptied: %v, %v", info, err)
	}
	search(t, ro, "apples", "", "https://a/")
}
