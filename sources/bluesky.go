package sources

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/bluesky-social/indigo/atproto/atclient"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/makew0rld/search/database"
	_ "github.com/mattn/go-sqlite3"
)

// Bluesky gets the links in posts, reposts, and bookmarks. The posts
// themselves are only archived.
type Bluesky struct {
	Handle string
	// AppPassword is optional, but bookmarks are skipped without it
	AppPassword string
	// Archive is the path of a database with the original JSON of every post.
	// Nothing is ever deleted from it, even if it's gone from Bluesky.
	Archive   string
	UserAgent string

	// Set by tests
	api       string
	directory identity.Directory
}

func (b *Bluesky) Name() string { return "bluesky" }

const blueskySchema = `CREATE TABLE IF NOT EXISTS items (
	-- 'feed' for posts and reposts, or 'bookmarks'
	collection TEXT NOT NULL,
	-- AT URI of the post, repost, or bookmarked post
	uri TEXT NOT NULL,
	-- As returned by app.bsky.feed.getAuthorFeed or app.bsky.bookmark.getBookmarks
	json TEXT NOT NULL,
	archived_at TEXT NOT NULL,
	PRIMARY KEY (collection, uri)
)`

func (b *Bluesky) Fetch(ctx context.Context) (*Result, error) {
	db, err := sql.Open("sqlite3", "file:"+b.Archive+"?_txlock=immediate&_busy_timeout=10000")
	if err != nil {
		return nil, err
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, blueskySchema); err != nil {
		return nil, fmt.Errorf("opening %s: %w", b.Archive, err)
	}

	// If updating fails, the existing archive is still useful
	updateErr := b.updateFeed(ctx, db)
	if updateErr != nil {
		updateErr = fmt.Errorf("updating posts: %w", updateErr)
	}
	if b.AppPassword != "" {
		if err := b.updateBookmarks(ctx, db); err != nil {
			updateErr = errors.Join(updateErr, fmt.Errorf("updating bookmarks: %w", err))
		}
	}
	res, err := readBluesky(ctx, db)
	return res, errors.Join(updateErr, err)
}

func (b *Bluesky) updateFeed(ctx context.Context, db *sql.DB) error {
	client := b.configure(atclient.NewAPIClient(b.publicAPI()))
	params := map[string]any{"actor": b.Handle, "filter": "posts_with_replies", "limit": 100}
	return archiveNew(ctx, db, "feed", func(cursor string) ([]json.RawMessage, string, error) {
		if cursor != "" {
			params["cursor"] = cursor
		}
		var page struct {
			Cursor string            `json:"cursor"`
			Feed   []json.RawMessage `json:"feed"`
		}
		err := client.Get(ctx, "app.bsky.feed.getAuthorFeed", params, &page)
		return page.Feed, page.Cursor, err
	})
}

func (b *Bluesky) updateBookmarks(ctx context.Context, db *sql.DB) error {
	handle, err := syntax.ParseAtIdentifier(b.Handle)
	if err != nil {
		return err
	}
	directory := b.directory
	if directory == nil {
		directory = identity.DefaultDirectory()
	}
	client, err := atclient.LoginWithPassword(ctx, directory, handle, b.AppPassword, "", nil)
	if err != nil {
		return fmt.Errorf("login: %w", err)
	}
	// Bookmarks are stored by the Bluesky app, not the account's own server
	client = b.configure(client).WithService("did:web:api.bsky.app#bsky_appview")

	params := map[string]any{"limit": 100}
	return archiveNew(ctx, db, "bookmarks", func(cursor string) ([]json.RawMessage, string, error) {
		if cursor != "" {
			params["cursor"] = cursor
		}
		var page struct {
			Cursor    string            `json:"cursor"`
			Bookmarks []json.RawMessage `json:"bookmarks"`
		}
		err := client.Get(ctx, "app.bsky.bookmark.getBookmarks", params, &page)
		return page.Bookmarks, page.Cursor, err
	})
}

func (b *Bluesky) publicAPI() string {
	if b.api != "" {
		return b.api
	}
	return "https://public.api.bsky.app"
}

func (b *Bluesky) configure(c *atclient.APIClient) *atclient.APIClient {
	c.Client = apiClient
	c.Headers.Set("User-Agent", b.UserAgent)
	return c
}

// archiveNew saves new items from a paginated API that returns the newest
// first. It stops at the first page that has only archived items.
//
// Everything is saved at once at the end. Otherwise being interrupted would
// leave a gap that later updates never reach.
func archiveNew(
	ctx context.Context, db *sql.DB, collection string,
	getPage func(cursor string) (items []json.RawMessage, next string, err error),
) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	cursor := ""
	for {
		items, next, err := getPage(cursor)
		if err != nil {
			return err
		}
		added, known := 0, 0
		for _, raw := range items {
			var item blueskyItem
			if err := json.Unmarshal(raw, &item); err != nil {
				return err
			}
			uri := item.uri()
			if uri == "" {
				continue // Bookmark of a deleted or blocked post
			}
			res, err := tx.ExecContext(ctx,
				`INSERT INTO items VALUES (?,?,?,?) ON CONFLICT DO NOTHING`,
				collection, uri, string(raw), time.Now().Format(time.RFC3339),
			)
			if err != nil {
				return err
			}
			if n, err := res.RowsAffected(); err != nil {
				return err
			} else if n > 0 {
				added++
			} else {
				known++
			}
		}
		if next == "" || next == cursor || (known > 0 && added == 0) {
			return tx.Commit()
		}
		cursor = next
	}
}

func readBluesky(ctx context.Context, db *sql.DB) (*Result, error) {
	rows, err := db.QueryContext(ctx, `SELECT json FROM items`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var res Result
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var item blueskyItem
		if err := json.Unmarshal(raw, &item); err != nil {
			return nil, err
		}
		res.Links = append(res.Links, item.post().links()...)
	}
	return &res, rows.Err()
}

// blueskyItem is a post or repost from a feed, or a bookmark.
type blueskyItem struct {
	Post *blueskyPost `json:"post"`
	// Reason is set for reposts
	Reason *struct {
		URI string `json:"uri"`
	} `json:"reason"`
	// Item is the bookmarked post
	Item *blueskyPost `json:"item"`
}

func (i *blueskyItem) post() *blueskyPost {
	if i.Item != nil {
		return i.Item
	}
	return i.Post
}

// uri returns a unique identifier, or an empty string if there is no post.
func (i *blueskyItem) uri() string {
	post := i.post()
	if post == nil || post.Record == nil {
		return ""
	}
	if i.Reason != nil && i.Reason.URI != "" {
		return i.Reason.URI
	}
	return post.URI
}

type blueskyExternal struct {
	URI         string `json:"uri"`
	Title       string `json:"title"`
	Description string `json:"description"`
}

type blueskyPost struct {
	URI    string `json:"uri"`
	Author struct {
		DID string `json:"did"`
	} `json:"author"`
	Record *struct {
		Facets []struct {
			Features []struct {
				Type string `json:"$type"`
				URI  string `json:"uri"`
			} `json:"features"`
		} `json:"facets"`
	} `json:"record"`
	Embed *struct {
		External *blueskyExternal `json:"external"`
		// Media is used when the post is also quoting another one
		Media *struct {
			External *blueskyExternal `json:"external"`
		} `json:"media"`
	} `json:"embed"`
}

// links returns the links in the text of a post, and in its link preview.
func (p *blueskyPost) links() []database.Link {
	rkey := p.URI[strings.LastIndex(p.URI, "/")+1:]
	// Unlike with handles, links with DIDs never break
	postURL := "https://bsky.app/profile/" + p.Author.DID + "/post/" + rkey

	var links []database.Link
	for _, facet := range p.Record.Facets {
		for _, feature := range facet.Features {
			if feature.Type != "app.bsky.richtext.facet#link" {
				continue
			}
			if u, ok := NormalizeURL(feature.URI); ok {
				links = append(links, database.Link{URL: u, FoundIn: postURL})
			}
		}
	}
	if p.Embed == nil {
		return links
	}
	external := p.Embed.External
	if external == nil && p.Embed.Media != nil {
		external = p.Embed.Media.External
	}
	if external != nil {
		if u, ok := NormalizeURL(external.URI); ok {
			links = append(links, database.Link{
				URL:         u,
				FoundIn:     postURL,
				Title:       external.Title,
				Description: external.Description,
			})
		}
	}
	return links
}
