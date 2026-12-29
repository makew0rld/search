package sources

import (
	"context"
	"fmt"
	"net/http"
	"net/url"

	"github.com/makew0rld/search/database"
)

// Variable so that tests can change it
var hackerNewsAPI = "https://hn.algolia.com"

// HackerNews gets submissions, their discussions, and the links in comments.
type HackerNews struct {
	Username  string
	UserAgent string
}

func (h *HackerNews) Name() string { return "hackernews" }

func (h *HackerNews) Fetch(ctx context.Context) (*Result, error) {
	// The most the API returns for one search, even with multiple pages
	const limit = 1000

	var res Result
	query := url.Values{
		"tags":        {"author_" + h.Username + ",(story,comment)"},
		"hitsPerPage": {fmt.Sprint(limit)},
	}
	for {
		req, err := http.NewRequestWithContext(ctx, "GET", hackerNewsAPI+"/api/v1/search_by_date?"+query.Encode(), nil)
		if err != nil {
			return nil, err
		}
		var page struct {
			Hits []hackerNewsItem `json:"hits"`
		}
		if err := doJSON(req, h.UserAgent, &page); err != nil {
			return &res, err
		}
		for _, item := range page.Hits {
			res.Links = append(res.Links, item.links()...)
		}
		if len(page.Hits) < limit {
			return &res, nil
		}
		query.Set("numericFilters", fmt.Sprintf("created_at_i<%d", page.Hits[len(page.Hits)-1].CreatedAt))
	}
}

type hackerNewsItem struct {
	ID        string `json:"objectID"`
	CreatedAt int64  `json:"created_at_i"`
	// Title is empty for comments
	Title string `json:"title"`
	// URL is empty for comments and text submissions
	URL         string `json:"url"`
	StoryText   string `json:"story_text"`
	CommentText string `json:"comment_text"`
}

func (i *hackerNewsItem) links() []database.Link {
	itemURL := "https://news.ycombinator.com/item?id=" + i.ID
	links := htmlLinks(i.StoryText+i.CommentText, "a[href]", itemURL)
	if i.Title != "" {
		links = append(links, database.Link{URL: itemURL, Title: i.Title})
	}
	if u, ok := NormalizeURL(i.URL); ok {
		links = append(links, database.Link{URL: u, FoundIn: itemURL, Title: i.Title})
	}
	return links
}
