package config

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/BurntSushi/toml"
)

type Config struct {
	Title         string `toml:"title"`
	Database      string `toml:"database"`
	Address       string `toml:"address"`
	UserAgent     string `toml:"user_agent"`
	PandocPath    string `toml:"pandoc_path"`
	PdfToTextPath string `toml:"pdftotext_path"`

	// Sources are nil if they aren't in the config file
	Mastodon   *Mastodon   `toml:"mastodon"`
	Bluesky    *Bluesky    `toml:"bluesky"`
	HackerNews *HackerNews `toml:"hackernews"`
	Bookmarks  *Bookmarks  `toml:"bookmarks"`
	Website    *Website    `toml:"website"`
}

type Mastodon struct {
	Account        string `toml:"account"`
	ArchiveDir     string `toml:"archive_dir"`
	Command        string `toml:"command"`
	IncludePrivate bool   `toml:"include_private"`
}

type Bluesky struct {
	Handle      string `toml:"handle"`
	AppPassword string `toml:"app_password"`
	Archive     string `toml:"archive"`
}

type HackerNews struct {
	Username string `toml:"username"`
}

type Bookmarks struct {
	File string `toml:"file"`
}

type Website struct {
	Seeds []string `toml:"seeds"`
	Pages string   `toml:"pages"`

	PagesRe *regexp.Regexp `toml:"-"`
}

func Load(path string) (*Config, error) {
	c := &Config{
		Title:         "Personal search",
		Database:      "data/search.db",
		Address:       "127.0.0.1:8000",
		UserAgent:     "Go-http-client/1.1",
		PandocPath:    "pandoc",
		PdfToTextPath: "pdftotext",
	}
	if _, err := toml.DecodeFile(path, c); err != nil {
		return nil, err
	}

	paths := []*string{&c.Database}
	if c.Mastodon != nil {
		if c.Mastodon.Command == "" {
			c.Mastodon.Command = "mastodon-archive"
		}
		if c.Mastodon.Account == "" || c.Mastodon.ArchiveDir == "" {
			return nil, fmt.Errorf("mastodon: account and archive_dir are required")
		}
		paths = append(paths, &c.Mastodon.ArchiveDir)
	}
	if c.Bluesky != nil {
		c.Bluesky.Handle = strings.TrimPrefix(c.Bluesky.Handle, "@")
		if c.Bluesky.Handle == "" {
			return nil, fmt.Errorf("bluesky: handle is required")
		}
		if c.Bluesky.Archive == "" {
			c.Bluesky.Archive = "data/bluesky.db"
		}
		paths = append(paths, &c.Bluesky.Archive)
	}
	if c.HackerNews != nil && c.HackerNews.Username == "" {
		return nil, fmt.Errorf("hackernews: username is required")
	}
	if c.Bookmarks != nil {
		if c.Bookmarks.File == "" {
			return nil, fmt.Errorf("bookmarks: file is required")
		}
		paths = append(paths, &c.Bookmarks.File)
	}
	if c.Website != nil {
		if len(c.Website.Seeds) == 0 || c.Website.Pages == "" {
			return nil, fmt.Errorf("website: seeds and pages are required")
		}
		var err error
		if c.Website.PagesRe, err = regexp.Compile(c.Website.Pages); err != nil {
			return nil, fmt.Errorf("website: pages: %w", err)
		}
	}

	for _, p := range paths {
		if rest, ok := strings.CutPrefix(*p, "~/"); ok {
			home, err := os.UserHomeDir()
			if err != nil {
				return nil, err
			}
			*p = filepath.Join(home, rest)
		}
	}
	return c, nil
}
