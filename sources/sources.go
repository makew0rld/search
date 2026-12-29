// Package sources finds links to put in the search engine.
package sources

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/makew0rld/search/database"
)

// Source is somewhere that links come from.
type Source interface {
	// Name is used on the command line and as the label in search results.
	Name() string
	// Fetch returns everything the source has, not just what is new.
	// It can return a usable Result along with an error.
	Fetch(ctx context.Context) (*Result, error)
}

type Result struct {
	Links []database.Link
	// Refresh is URLs to crawl every time, replacing the saved content. Other
	// links are only crawled once.
	Refresh []string
}

// NormalizeURL returns a consistent version of the URL. It returns false if
// the URL shouldn't be crawled.
func NormalizeURL(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", false
	}
	u.Fragment = ""
	u.RawFragment = ""
	if u.Path == "" {
		u.Path = "/"
	}
	// Old Reddit works without JavaScript and has no robots.txt
	if u.Host == "www.reddit.com" {
		u.Host = "old.reddit.com"
	}
	return u.String(), true
}

// htmlLinks returns the links in some HTML that match the CSS selector.
func htmlLinks(html, selector, foundIn string) []database.Link {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil {
		return nil
	}
	var links []database.Link
	doc.Find(selector).Each(func(_ int, a *goquery.Selection) {
		if u, ok := NormalizeURL(a.AttrOr("href", "")); ok {
			links = append(links, database.Link{URL: u, FoundIn: foundIn})
		}
	})
	return links
}

var apiClient = &http.Client{Timeout: 30 * time.Second}

// doJSON makes an API request and decodes the response into out.
func doJSON(req *http.Request, userAgent string, out any) error {
	req.Header.Set("User-Agent", userAgent)
	resp, err := apiClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return fmt.Errorf("%s%s: %s: %s", req.URL.Host, req.URL.Path, resp.Status, msg)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}
