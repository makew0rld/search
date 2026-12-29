package sources

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/makew0rld/search/database"
)

// Mastodon gets the links in posts, boosts, and bookmarks. The posts themselves
// are only archived, using mastodon-archive.
// https://src.alexschroeder.ch/mastodon-archive.git
type Mastodon struct {
	// Command is the path of the mastodon-archive binary
	Command string
	// Dir is the folder with the archive and login secrets
	Dir string
	// Account looks like user@example.com
	Account string
	// IncludePrivate also uses links in direct and followers-only posts
	IncludePrivate bool
}

func (m *Mastodon) Name() string { return "mastodon" }

func (m *Mastodon) Fetch(ctx context.Context) (*Result, error) {
	user, domain, ok := strings.Cut(m.Account, "@")
	if !ok || user == "" || domain == "" {
		return nil, fmt.Errorf("account must look like user@example.com: %q", m.Account)
	}
	archive := domain + ".user." + user + ".json"
	secrets := []string{domain + ".client.secret", domain + ".user." + user + ".secret"}

	// If updating fails, the existing archive is still useful
	updateErr := m.update(ctx, archive, secrets)
	if updateErr != nil {
		updateErr = fmt.Errorf("updating archive: %w", updateErr)
	}
	a, err := readArchive(filepath.Join(m.Dir, archive))
	if err != nil {
		return nil, errors.Join(updateErr, err)
	}
	return m.parse(a), updateErr
}

// update adds new posts to the archive.
//
// Old posts may have been deleted from the server, making the archive the only
// copy. mastodon-archive overwrites its file in place, so it's run on a copy,
// which only replaces the original if nothing was lost.
func (m *Mastodon) update(ctx context.Context, archive string, secrets []string) error {
	for _, name := range secrets {
		if _, err := os.Stat(filepath.Join(m.Dir, name)); err != nil {
			return fmt.Errorf("not logged in, run this in %s: mastodon-archive login %s", m.Dir, m.Account)
		}
	}

	// This has to be on the same filesystem for the rename
	tmp, err := os.MkdirTemp(m.Dir, ".update-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	for _, name := range append([]string{archive}, secrets...) {
		data, err := os.ReadFile(filepath.Join(m.Dir, name))
		if errors.Is(err, os.ErrNotExist) && name == archive {
			continue // First run
		}
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(tmp, name), data, 0o600); err != nil {
			return err
		}
	}

	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, m.Command, "--quiet", "archive", "--no-favourites", m.Account)
	cmd.Dir = tmp
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("mastodon-archive: %w: %s", err, strings.TrimSpace(string(out)))
	}

	return replaceArchive(filepath.Join(m.Dir, archive), filepath.Join(tmp, archive))
}

// replaceArchive moves the updated archive into place. It fails if anything in
// the original is missing or different in the updated one.
func replaceArchive(original, updated string) error {
	after, err := readItems(updated)
	if err != nil {
		return err
	}
	before, err := readItems(original)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	lost := 0
	for key, item := range before {
		if !bytes.Equal(item, after[key]) {
			lost++
		}
	}
	if lost > 0 {
		return fmt.Errorf("%d archived items missing or changed after update, keeping the old archive", lost)
	}

	f, err := os.Open(updated)
	if err != nil {
		return err
	}
	err = f.Sync()
	f.Close()
	if err != nil {
		return err
	}
	return os.Rename(updated, original)
}

// readItems returns the JSON of every item in the archive, by collection and ID.
func readItems(path string) (map[string][]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var collections struct {
		Statuses   []json.RawMessage `json:"statuses"`
		Bookmarks  []json.RawMessage `json:"bookmarks"`
		Favourites []json.RawMessage `json:"favourites"`
		Mentions   []json.RawMessage `json:"mentions"`
	}
	if err := json.Unmarshal(data, &collections); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	items := make(map[string][]byte)
	for name, collection := range map[string][]json.RawMessage{
		"statuses":   collections.Statuses,
		"bookmarks":  collections.Bookmarks,
		"favourites": collections.Favourites,
		"mentions":   collections.Mentions,
	} {
		for _, raw := range collection {
			var item struct {
				// Either a number or string, depending on the server
				ID json.RawMessage `json:"id"`
			}
			if err := json.Unmarshal(raw, &item); err != nil {
				return nil, fmt.Errorf("%s: %w", path, err)
			}
			var compact bytes.Buffer
			if err := json.Compact(&compact, raw); err != nil {
				return nil, err
			}
			items[name+" "+strings.Trim(string(item.ID), `"`)] = compact.Bytes()
		}
	}
	return items, nil
}

type archiveFile struct {
	Statuses  []*status `json:"statuses"`
	Bookmarks []*status `json:"bookmarks"`
}

type status struct {
	URL        string  `json:"url"`
	URI        string  `json:"uri"`
	Content    string  `json:"content"`
	Visibility string  `json:"visibility"`
	Reblog     *status `json:"reblog"`
	Card       *struct {
		URL         string `json:"url"`
		Title       string `json:"title"`
		Description string `json:"description"`
	} `json:"card"`
}

func readArchive(path string) (*archiveFile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var a archiveFile
	if err := json.Unmarshal(data, &a); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &a, nil
}

func (m *Mastodon) parse(a *archiveFile) *Result {
	var res Result
	for _, list := range [][]*status{a.Statuses, a.Bookmarks} {
		for _, s := range list {
			if s == nil {
				continue
			}
			if s.Reblog != nil {
				s = s.Reblog
			}
			if !m.IncludePrivate && s.Visibility != "public" && s.Visibility != "unlisted" {
				continue
			}
			res.Links = append(res.Links, s.links()...)
		}
	}
	return &res
}

// links returns the links in a post, not including mentions and hashtags.
func (s *status) links() []database.Link {
	postURL := s.URL
	if postURL == "" {
		postURL = s.URI
	}
	// Hashtags have the mention class too
	links := htmlLinks(s.Content, "a[href]:not(.mention)", postURL)
	if s.Card != nil && len(links) > 0 {
		// Mastodon makes the card from the first link that has a preview. Its
		// URL can be a canonical one that differs from the link in the post.
		target := 0
		if cardURL, ok := NormalizeURL(s.Card.URL); ok {
			for i := range links {
				if links[i].URL == cardURL {
					target = i
					break
				}
			}
		}
		links[target].Title = s.Card.Title
		links[target].Description = s.Card.Description
	}
	return links
}
