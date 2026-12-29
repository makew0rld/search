// Package database stores pages and makes them searchable.
//
// The pages table is an archive: things it holds may no longer exist online,
// so real content is never deleted. Only the pages_fts index is disposable.
package database

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

// Links that fail to crawl are tried again on later updates, up to this many
// times in total.
const maxAttempts = 3

const schema = `
CREATE TABLE IF NOT EXISTS pages (
	id INTEGER PRIMARY KEY,
	url TEXT NOT NULL UNIQUE,
	title TEXT NOT NULL,
	body TEXT NOT NULL,
	-- Text from a link preview or bookmark title, not from the page itself
	preview TEXT NOT NULL DEFAULT '',
	-- True if crawling failed and there is only preview text
	preview_only INTEGER NOT NULL DEFAULT 0,
	crawled_at TEXT NOT NULL
);

-- Every link found by a source, and where it was found
CREATE TABLE IF NOT EXISTS links (
	url TEXT NOT NULL,
	source TEXT NOT NULL,
	found_in TEXT NOT NULL,
	title TEXT NOT NULL,
	description TEXT NOT NULL,
	PRIMARY KEY (url, source, found_in)
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS crawl_log (
	url TEXT PRIMARY KEY,
	-- Differs from url after a redirect
	final_url TEXT NOT NULL,
	attempts INTEGER NOT NULL,
	-- Empty on success
	error TEXT NOT NULL
) WITHOUT ROWID;

CREATE VIEW IF NOT EXISTS page_sources AS
	SELECT coalesce(c.final_url, l.url) AS url, l.source, l.found_in
	FROM links l LEFT JOIN crawl_log c ON c.url = l.url;

CREATE VIRTUAL TABLE IF NOT EXISTS pages_fts USING fts5(
	url, title, body, preview,
	content = 'pages', content_rowid = 'id', tokenize = 'porter'
);
CREATE TRIGGER IF NOT EXISTS pages_insert AFTER INSERT ON pages BEGIN
	INSERT INTO pages_fts(rowid, url, title, body, preview)
	VALUES (new.id, new.url, new.title, new.body, new.preview);
END;
CREATE TRIGGER IF NOT EXISTS pages_delete AFTER DELETE ON pages BEGIN
	INSERT INTO pages_fts(pages_fts, rowid, url, title, body, preview)
	VALUES ('delete', old.id, old.url, old.title, old.body, old.preview);
END;
CREATE TRIGGER IF NOT EXISTS pages_update AFTER UPDATE ON pages BEGIN
	INSERT INTO pages_fts(pages_fts, rowid, url, title, body, preview)
	VALUES ('delete', old.id, old.url, old.title, old.body, old.preview);
	INSERT INTO pages_fts(rowid, url, title, body, preview)
	VALUES (new.id, new.url, new.title, new.body, new.preview);
END;
`

type DB struct {
	db *sql.DB
}

// Open opens the database for writing, creating it if needed.
func Open(path string) (*DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	// Use IMMEDIATE transactions because they are better
	// https://kerkour.com/sqlite-for-servers
	db, err := sql.Open("sqlite3", "file:"+path+"?_txlock=immediate&_journal_mode=WAL&_busy_timeout=10000")
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("creating schema: %w", err)
	}
	return &DB{db}, nil
}

// OpenReadOnly opens an existing database for searching.
func OpenReadOnly(path string) (*DB, error) {
	db, err := sql.Open("sqlite3", "file:"+path+"?mode=ro&_busy_timeout=10000")
	if err != nil {
		return nil, err
	}
	// This needs Scan to finish the read. Otherwise it would stay open, and stop
	// the write-ahead log from ever being emptied.
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM (SELECT 1 FROM pages_fts LIMIT 1)`).Scan(&n); err != nil {
		db.Close()
		return nil, fmt.Errorf("opening %s: %w", path, err)
	}
	return &DB{db}, nil
}

func (d *DB) Close() error {
	return d.db.Close()
}

// Checkpoint merges the write-ahead log into the main database file and empties
// it. SQLite only does this by itself when the last connection closes, and only
// if that connection isn't read-only like the web server's.
func (d *DB) Checkpoint() error {
	var busy, frames, moved int
	err := d.db.QueryRow(`PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &frames, &moved)
	if err != nil {
		return err
	}
	if busy != 0 {
		return errors.New("database is in use")
	}
	return nil
}

type Link struct {
	URL string
	// FoundIn is the URL of the post or page with the link, if there is one
	FoundIn string
	// Title and Description are optional preview text
	Title       string
	Description string
}

// AddLinks saves links found by a source. Links saved earlier are kept, even if
// the source no longer has them.
func (d *DB) AddLinks(source string, links []Link) error {
	tx, err := d.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for _, l := range links {
		_, err := tx.Exec(
			`INSERT INTO links VALUES (?,?,?,?,?)
			ON CONFLICT DO UPDATE SET title = excluded.title, description = excluded.description
			WHERE excluded.title != '' OR excluded.description != ''`,
			l.URL, source, l.FoundIn, l.Title, l.Description,
		)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

// PendingURLs returns the links that should be crawled: those without content
// that were never tried, or that failed and have tries left.
func (d *DB) PendingURLs() ([]string, error) {
	rows, err := d.db.Query(
		`SELECT DISTINCT l.url FROM links l LEFT JOIN crawl_log c ON c.url = l.url
		WHERE NOT EXISTS (SELECT 1 FROM pages p WHERE p.url = l.url AND NOT p.preview_only)
		AND (c.url IS NULL OR (c.error != '' AND c.attempts < ?))`,
		maxAttempts,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var urls []string
	for rows.Next() {
		var url string
		if err := rows.Scan(&url); err != nil {
			return nil, err
		}
		urls = append(urls, url)
	}
	return urls, rows.Err()
}

type CrawledPage struct {
	// URL is what was requested, FinalURL is where it was after redirects
	URL      string
	FinalURL string
	Title    string
	Body     string
}

// AddCrawled saves a crawled page. Real content that is already saved is only
// replaced if overwrite is true.
func (d *DB) AddCrawled(p *CrawledPage, overwrite bool) error {
	tx, err := d.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if err := logCrawl(tx, p.URL, p.FinalURL, ""); err != nil {
		return err
	}
	_, err = tx.Exec(
		`INSERT INTO pages (url, title, body, crawled_at) VALUES (?,?,?,?)
		ON CONFLICT(url) DO UPDATE SET
			title = excluded.title, body = excluded.body, crawled_at = excluded.crawled_at, preview_only = 0
		WHERE preview_only OR ?`,
		p.FinalURL, p.Title, p.Body, time.Now().Format(time.RFC3339), overwrite,
	)
	if err != nil {
		return err
	}
	if p.FinalURL != p.URL {
		// The preview made when this URL failed earlier is now redundant
		if _, err := tx.Exec(`DELETE FROM pages WHERE url = ? AND preview_only`, p.URL); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// AddFailure records that a URL couldn't be crawled.
func (d *DB) AddFailure(url string, crawlErr error) error {
	return logCrawl(d.db, url, url, crawlErr.Error())
}

type execer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

func logCrawl(e execer, url, finalURL, crawlErr string) error {
	// A failure must not hide an earlier success
	_, err := e.Exec(
		`INSERT INTO crawl_log VALUES (?,?,1,?)
		ON CONFLICT(url) DO UPDATE SET
			final_url = excluded.final_url, attempts = attempts + 1, error = excluded.error
		WHERE excluded.error = '' OR error != ''`,
		url, finalURL, crawlErr,
	)
	return err
}

// ApplyPreviews adds link preview text to crawled pages, and creates pages
// from previews for links that couldn't be crawled.
func (d *DB) ApplyPreviews() error {
	tx, err := d.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	const previews = `
		WITH found AS (
			SELECT DISTINCT coalesce(c.final_url, l.url) AS url, l.title, l.description,
				coalesce(c.error, '') != '' AS failed
			FROM links l LEFT JOIN crawl_log c ON c.url = l.url
			WHERE l.title != '' OR l.description != ''
		), previews AS (
			SELECT url, max(title) AS title, max(failed) AS failed,
				group_concat(trim(title || char(10) || description, char(10)), char(10) ORDER BY title, description) AS text
			FROM found GROUP BY url
		)`
	_, err = tx.Exec(previews+`
		INSERT INTO pages (url, title, body, preview_only, crawled_at)
		SELECT url, title, '', 1, ? FROM previews
		WHERE failed AND url NOT IN (SELECT url FROM pages)`,
		time.Now().Format(time.RFC3339),
	)
	if err != nil {
		return err
	}
	_, err = tx.Exec(previews + `
		UPDATE pages SET
			preview = previews.text,
			title = CASE WHEN pages.title = '' THEN previews.title ELSE pages.title END
		FROM previews
		WHERE pages.url = previews.url AND pages.preview != previews.text`)
	if err != nil {
		return err
	}
	return tx.Commit()
}

type Page struct {
	ID          int64
	URL         string
	Title       string
	Body        string
	Preview     string
	PreviewOnly bool
	CrawledAt   time.Time
	Labels      []Label
}

// Label is a source that a page came from.
type Label struct {
	Source string
	// FoundIn is where the source linked to the page, if known
	FoundIn string
}

// Search returns results for the given FTS5 query string, optionally only from
// one source. Bodies are not included.
func (d *DB) Search(query, source string) ([]*Page, error) {
	rows, err := d.db.Query(
		`WITH labels AS (
			SELECT url, group_concat(source || ' ' || found_in, char(10)) AS labels FROM (
				SELECT url, source, max(found_in) AS found_in
				FROM page_sources GROUP BY url, source ORDER BY source
			) GROUP BY url
		)
		SELECT p.id, p.url, p.title, p.preview_only, coalesce(labels.labels, '')
		FROM pages_fts JOIN pages p ON p.id = pages_fts.rowid
		LEFT JOIN labels ON labels.url = p.url
		WHERE pages_fts MATCH ?1
		AND (?2 = '' OR p.url IN (SELECT url FROM page_sources WHERE source = ?2))
		ORDER BY pages_fts.rank`,
		query, source)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var pages []*Page
	for rows.Next() {
		var p Page
		var labels string
		err := rows.Scan(&p.ID, &p.URL, &p.Title, &p.PreviewOnly, &labels)
		if err != nil {
			return nil, err
		}
		for line := range strings.Lines(labels) {
			source, foundIn, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
			p.Labels = append(p.Labels, Label{source, foundIn})
		}
		pages = append(pages, &p)
	}
	return pages, rows.Err()
}

// Page returns a single page with its whole body, or sql.ErrNoRows.
func (d *DB) Page(id int64) (*Page, error) {
	p := Page{ID: id}
	var crawledAt string
	err := d.db.QueryRow(
		`SELECT url, title, body, preview, preview_only, crawled_at FROM pages WHERE id = ?`, id,
	).Scan(&p.URL, &p.Title, &p.Body, &p.Preview, &p.PreviewOnly, &crawledAt)
	if err != nil {
		return nil, err
	}
	p.CrawledAt, _ = time.Parse(time.RFC3339, crawledAt)
	return &p, nil
}

// Sources returns the names of all sources that have added something.
func (d *DB) Sources() ([]string, error) {
	rows, err := d.db.Query(`SELECT DISTINCT source FROM page_sources ORDER BY source`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var sources []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		sources = append(sources, s)
	}
	return sources, rows.Err()
}
