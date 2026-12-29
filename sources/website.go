package sources

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/makew0rld/search/database"
)

// Website finds the pages of a personal website, and everything they link to.
type Website struct {
	// Seeds are pages that link to all the other pages
	Seeds []string
	// Pages matches URLs of pages on the website, as opposed to external links
	Pages     *regexp.Regexp
	UserAgent string
}

func (w *Website) Name() string { return "website" }

func (w *Website) Fetch(ctx context.Context) (*Result, error) {
	var res Result
	var errs []error
	pages := make(map[string]bool)

	for _, seed := range w.Seeds {
		links, err := w.links(ctx, seed)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, link := range links {
			if w.Pages.MatchString(link) && !pages[link] {
				pages[link] = true
				res.Refresh = append(res.Refresh, link)
				res.Links = append(res.Links, database.Link{URL: link, FoundIn: seed})
			}
		}
	}
	for page := range pages {
		links, err := w.links(ctx, page)
		if err != nil {
			// One broken page isn't worth failing over
			slog.Warn("website: skipping page", "err", err)
			continue
		}
		for _, link := range links {
			if !pages[link] {
				res.Links = append(res.Links, database.Link{URL: link, FoundIn: page})
			}
		}
	}
	return &res, errors.Join(errs...)
}

func (w *Website) links(ctx context.Context, page string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", page, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", w.UserAgent)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", page, resp.Status)
	}
	doc, err := goquery.NewDocumentFromReader(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", page, err)
	}

	var links []string
	doc.Find("a[href]").Each(func(_ int, a *goquery.Selection) {
		href, err := url.Parse(a.AttrOr("href", ""))
		if err != nil {
			return
		}
		if u, ok := NormalizeURL(resp.Request.URL.ResolveReference(href).String()); ok {
			links = append(links, u)
		}
	})
	return links, nil
}
