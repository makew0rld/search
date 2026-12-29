package sources

import (
	"context"
	"os"
	"strings"

	"github.com/PuerkitoBio/goquery"
	"github.com/makew0rld/search/database"
)

// Bookmarks reads an HTML file of bookmarks exported from a browser.
type Bookmarks struct {
	File string
}

func (b *Bookmarks) Name() string { return "bookmarks" }

func (b *Bookmarks) Fetch(ctx context.Context) (*Result, error) {
	f, err := os.Open(b.File)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	doc, err := goquery.NewDocumentFromReader(f)
	if err != nil {
		return nil, err
	}

	var res Result
	doc.Find("a[href]").Each(func(_ int, a *goquery.Selection) {
		if u, ok := NormalizeURL(a.AttrOr("href", "")); ok {
			res.Links = append(res.Links, database.Link{URL: u, Title: strings.TrimSpace(a.Text())})
		}
	})
	return &res, nil
}
