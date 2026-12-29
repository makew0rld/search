package sources

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/bluesky-social/indigo/atproto/identity"
)

func blueskyTestPost(n int) string {
	return fmt.Sprintf(`{"uri": "at://did:plc:me/app.bsky.feed.post/%d", "author": {"did": "did:plc:me"},
		"record": {"facets": [{"features": [
			{"$type": "app.bsky.richtext.facet#link", "uri": "https://a.example/%d"},
			{"$type": "app.bsky.richtext.facet#tag", "tag": "x"}]}]}}`, n, n)
}

// TestBluesky uses a fake server for everything, including login.
func TestBluesky(t *testing.T) {
	feed := map[string]string{
		"": `{"cursor": "2", "feed": [{"post": ` + blueskyTestPost(1) + `},
			{"post": ` + blueskyTestPost(1) + `, "reason": {"uri": "at://did:plc:me/app.bsky.feed.repost/9"}}]}`,
		"2": `{"feed": [{"post": {"uri": "at://did:plc:me/app.bsky.feed.post/2", "author": {"did": "did:plc:me"}, "record": {},
			"embed": {"media": {"external": {"uri": "https://card.example", "title": "T", "description": "D"}}}}}]}`,
	}
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/xrpc/app.bsky.feed.getAuthorFeed":
			requests++
			fmt.Fprint(w, feed[r.FormValue("cursor")])
		case "/xrpc/com.atproto.server.createSession":
			var body map[string]string
			json.NewDecoder(r.Body).Decode(&body)
			if r.Method != "POST" || body["identifier"] != "did:plc:me" || body["password"] != "secret" {
				http.Error(w, "bad login", http.StatusUnauthorized)
				return
			}
			fmt.Fprint(w, `{"accessJwt": "token", "refreshJwt": "refresh", "did": "did:plc:me", "handle": "me.example"}`)
		case "/xrpc/app.bsky.bookmark.getBookmarks":
			if r.Header.Get("Authorization") != "Bearer token" || r.Header.Get("Atproto-Proxy") == "" {
				http.Error(w, "no token", http.StatusUnauthorized)
				return
			}
			fmt.Fprint(w, `{"bookmarks": [{"subject": {}, "item": `+blueskyTestPost(5)+`},
				{"subject": {}, "item": {"uri": "at://gone", "notFound": true}}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	directory := identity.NewMockDirectory()
	directory.Insert(identity.Identity{
		DID:    "did:plc:me",
		Handle: "me.example",
		Services: map[string]identity.ServiceEndpoint{
			"atproto_pds": {Type: "AtprotoPersonalDataServer", URL: srv.URL},
		},
	})

	b := &Bluesky{
		Handle:    "me.example",
		Archive:   filepath.Join(t.TempDir(), "bluesky.db"),
		api:       srv.URL,
		directory: directory,
	}
	fetch := func(wantLinks int, wantErr bool) *Result {
		t.Helper()
		res, err := b.Fetch(context.Background())
		if (err != nil) != wantErr {
			t.Fatalf("err = %v", err)
		}
		if len(res.Links) != wantLinks {
			t.Fatalf("got %d links, want %d: %+v", len(res.Links), wantLinks, res.Links)
		}
		return res
	}

	found := false
	for _, l := range fetch(3, false).Links {
		if l.URL == "https://card.example/" {
			found = l.Title == "T" && l.FoundIn == "https://bsky.app/profile/did:plc:me/post/2"
		}
	}
	if !found {
		t.Error("link preview is missing or wrong")
	}

	// The second update stops at the first page
	requests = 0
	fetch(3, false)
	if requests != 1 {
		t.Errorf("made %d requests, want 1", requests)
	}

	// Deleted posts are kept
	feed[""] = `{"feed": []}`
	fetch(3, false)

	// A failed login doesn't stop everything else
	b.AppPassword = "wrong"
	fetch(3, true)
	b.AppPassword = "secret"
	fetch(4, false)

	// An error part way through saves nothing, so the next update isn't
	// fooled into stopping early
	feed[""] = `{"cursor": "bad", "feed": [{"post": ` + blueskyTestPost(7) + `}]}`
	fetch(4, true)
}

func TestHackerNews(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("tags") != "author_me,(story,comment)" {
			t.Errorf("tags = %q", r.FormValue("tags"))
		}
		fmt.Fprint(w, `{"hits": [
			{"objectID": "1", "title": "Story", "url": "https://a.example"},
			{"objectID": "2", "title": "Ask HN", "story_text": "<a href=\"https:&#x2F;&#x2F;b.example&#x2F;\">b</a>"},
			{"objectID": "3", "comment_text": "<a href=\"https://c.example/\">c</a>", "story_title": "Other", "story_url": "https://no.example"}
		]}`)
	}))
	defer srv.Close()
	old := hackerNewsAPI
	hackerNewsAPI = srv.URL
	defer func() { hackerNewsAPI = old }()

	res, err := (&HackerNews{Username: "me"}).Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	const item = "https://news.ycombinator.com/item?id="
	want := map[string]string{
		"https://a.example/": item + "1", item + "1": "",
		"https://b.example/": item + "2", item + "2": "",
		"https://c.example/": item + "3",
	}
	if len(res.Links) != len(want) {
		t.Errorf("got links %+v", res.Links)
	}
	for _, l := range res.Links {
		if foundIn, ok := want[l.URL]; !ok || foundIn != l.FoundIn {
			t.Errorf("unexpected link %+v", l)
		}
	}
}
