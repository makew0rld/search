// Package crawl downloads web pages and extracts their text.
package crawl

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"mime"
	"os"
	"os/exec"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/gocolly/colly/v2"
	"github.com/makew0rld/search/config"
	"github.com/makew0rld/search/database"
)

const workers = 5

// Crawl downloads the URLs and saves the results in the database. Pages that
// already have content are only replaced if overwrite is true.
//
// Pages that can't be crawled are logged and recorded in the database. The
// returned error is only for database problems and cancellation.
func Crawl(ctx context.Context, db *database.DB, cfg *config.Config, urls []string, overwrite bool) error {
	c := colly.NewCollector(
		colly.UserAgent(cfg.UserAgent),
		colly.StdlibContext(ctx),
		// Several links can redirect to the same page
		colly.AllowURLRevisit(),
	)
	c.IgnoreRobotsTxt = false
	c.SetRequestTimeout(30 * time.Second)

	// Unfortunately this is not a per domain/IP limit, but across all domains, I think
	// These values are pulled from cblgh/lieu and should be investigated
	c.Limit(&colly.LimitRule{DomainGlob: "*", Parallelism: 3, Delay: 200 * time.Millisecond})

	c.OnResponse(func(r *colly.Response) {
		r.Ctx.Put("response", r)
	})

	// Shuffle URLs to prevent repeated requests to the same domain
	rand.Shuffle(len(urls), func(i, j int) {
		urls[i], urls[j] = urls[j], urls[i]
	})

	queue := make(chan string)
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// After a database error, keep draining the queue so it never blocks
			failed := false
			for url := range queue {
				if failed || ctx.Err() != nil {
					continue
				}
				if err := crawlOne(ctx, c, db, cfg, url, overwrite); err != nil {
					errs <- err
					failed = true
				}
			}
		}()
	}
	for _, url := range urls {
		queue <- url
	}
	close(queue)
	wg.Wait()
	close(errs)

	if err := ctx.Err(); err != nil {
		return err
	}
	return <-errs
}

func crawlOne(ctx context.Context, c *colly.Collector, db *database.DB, cfg *config.Config, url string, overwrite bool) error {
	page, err := download(c, cfg, url)
	if ctx.Err() != nil {
		// Being interrupted isn't the page's fault
		return nil
	}
	if err != nil {
		slog.Warn("crawl failed", "url", url, "err", err)
		return db.AddFailure(url, err)
	}
	slog.Info("crawled", "url", url, "title", page.Title)
	return db.AddCrawled(page, overwrite)
}

func download(c *colly.Collector, cfg *config.Config, url string) (*database.CrawledPage, error) {
	reqCtx := colly.NewContext()
	// This blocks until OnResponse has run
	if err := c.Request("GET", url, nil, reqCtx, nil); err != nil {
		return nil, err
	}
	r, ok := reqCtx.GetAny("response").(*colly.Response)
	if !ok {
		return nil, fmt.Errorf("no response")
	}

	finalURL := *r.Request.URL
	finalURL.Fragment = ""
	page := &database.CrawledPage{URL: url, FinalURL: finalURL.String()}

	mediaType, _, _ := mime.ParseMediaType(r.Headers.Get("Content-Type"))
	switch mediaType {
	case "text/html":
		var err error
		page.Body, err = run(r.Body, cfg.PandocPath, "--quiet", "--sandbox", "-f", "html", "-t", "plain")
		if err != nil {
			return nil, fmt.Errorf("pandoc: %w", err)
		}
		doc, err := goquery.NewDocumentFromReader(bytes.NewReader(r.Body))
		if err != nil {
			return nil, err
		}
		page.Title = strings.TrimSpace(doc.Find("title").First().Text())
		if page.Title == "" {
			page.Title = strings.TrimSpace(doc.Find("h1").First().Text())
		}
	case "application/pdf":
		var err error
		page.Body, err = run(r.Body, cfg.PdfToTextPath, "-", "-")
		if err != nil {
			return nil, fmt.Errorf("pdftotext: %w", err)
		}
		page.Title = path.Base(finalURL.Path)
	case "text/plain":
		page.Body = string(r.Body)
		page.Title = path.Base(finalURL.Path)
	default:
		return nil, fmt.Errorf("unsupported media type %q", mediaType)
	}
	return page, nil
}

func run(stdin []byte, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Stdin = bytes.NewReader(stdin)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	return string(out), err
}
