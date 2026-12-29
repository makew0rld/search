package main

import (
	"context"
	"embed"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"slices"
	"syscall"
	"time"

	"github.com/makew0rld/search/config"
	"github.com/makew0rld/search/crawl"
	"github.com/makew0rld/search/database"
	"github.com/makew0rld/search/server"
	"github.com/makew0rld/search/sources"
)

//go:embed templates
var assetFS embed.FS

const usage = `Usage: search [flags] <command>

Commands:
  update [-every 24h] [source...]
        Get new links, then crawl them. Uses all sources in the config file by
        default. With -every, keep running and update at that interval.
  serve
        Run the web server.
  crawl <url...>
        Crawl specific URLs now, replacing any saved content.

Flags:
`

func main() {
	configPath := flag.String("config", "config.toml", "config file `path`")
	verbose := flag.Bool("v", false, "enable debug logging")
	flag.Usage = func() {
		fmt.Fprint(os.Stderr, usage)
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() == 0 {
		flag.Usage()
		os.Exit(2)
	}
	if *verbose {
		slog.SetLogLoggerLevel(slog.LevelDebug)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, *configPath, flag.Arg(0), flag.Args()[1:]); err != nil {
		slog.Error(flag.Arg(0)+" failed", "err", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, configPath, command string, args []string) error {
	cfg, err := config.Load(configPath)
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}

	if command == "serve" {
		db, err := database.OpenReadOnly(cfg.Database)
		if err != nil {
			return err
		}
		defer db.Close()
		return server.Serve(ctx, cfg.Address, cfg.Title, assetFS, db)
	}
	if !slices.Contains([]string{"update", "crawl"}, command) {
		return errors.New("unknown command")
	}

	db, err := database.Open(cfg.Database)
	if err != nil {
		return err
	}
	defer db.Close()

	if command == "update" {
		return updateCommand(ctx, db, cfg, args)
	}

	if len(args) == 0 {
		return errors.New("provide at least one URL")
	}
	var urls []string
	for _, arg := range args {
		url, ok := sources.NormalizeURL(arg)
		if !ok {
			return fmt.Errorf("can't crawl %q", arg)
		}
		urls = append(urls, url)
	}
	return withLock(cfg, db, func() error {
		if err := crawl.Crawl(ctx, db, cfg, urls, true); err != nil {
			return err
		}
		return db.ApplyPreviews()
	})
}

// withLock runs a function that writes to the database. It stops a manual
// command and a scheduled update from working at the same time.
func withLock(cfg *config.Config, db *database.DB, f func() error) error {
	lock, err := os.OpenFile(cfg.Database+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("another command is already running: %w", err)
	}
	err = f()
	// Failing is fine, as the next run will try again
	if err := db.Checkpoint(); err != nil {
		slog.Warn("checkpoint failed", "err", err)
	}
	return err
}

func updateCommand(ctx context.Context, db *database.DB, cfg *config.Config, args []string) error {
	flags := flag.NewFlagSet("update", flag.ExitOnError)
	every := flags.Duration("every", 0, "keep running and update at this `interval`")
	flags.Parse(args)

	for {
		err := withLock(cfg, db, func() error { return update(ctx, db, cfg, flags.Args()) })
		if *every <= 0 {
			return err
		}
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			slog.Error("update failed", "err", err)
		}
		slog.Info("waiting for next update", "in", *every)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(*every):
		}
	}
}

// update runs the named sources, or all of them if there are no names. A
// source failing doesn't stop the others, but is still returned as an error.
func update(ctx context.Context, db *database.DB, cfg *config.Config, names []string) error {
	enabled := enabledSources(cfg)
	for _, name := range names {
		if !slices.ContainsFunc(enabled, func(s sources.Source) bool { return s.Name() == name }) {
			return fmt.Errorf("source %q is not in the config file", name)
		}
	}

	var errs []error
	var refresh []string
	for _, s := range enabled {
		if len(names) > 0 && !slices.Contains(names, s.Name()) {
			continue
		}
		slog.Info("updating source", "source", s.Name())
		res, err := s.Fetch(ctx)
		if err != nil {
			slog.Error("source failed", "source", s.Name(), "err", err)
			errs = append(errs, fmt.Errorf("%s: %w", s.Name(), err))
		}
		if res == nil {
			continue
		}
		slog.Info("updated source", "source", s.Name(), "links", len(res.Links))
		if err := db.AddLinks(s.Name(), res.Links); err != nil {
			return err
		}
		refresh = append(refresh, res.Refresh...)
	}

	urls, err := db.PendingURLs()
	if err != nil {
		return err
	}
	urls = slices.DeleteFunc(urls, func(url string) bool { return slices.Contains(refresh, url) })

	slog.Info("refreshing pages", "count", len(refresh))
	if err := crawl.Crawl(ctx, db, cfg, refresh, true); err != nil {
		return err
	}
	slog.Info("crawling new links", "count", len(urls))
	if err := crawl.Crawl(ctx, db, cfg, urls, false); err != nil {
		return err
	}
	if err := db.ApplyPreviews(); err != nil {
		return err
	}
	return errors.Join(errs...)
}

func enabledSources(cfg *config.Config) []sources.Source {
	var s []sources.Source
	if c := cfg.Mastodon; c != nil {
		s = append(s, &sources.Mastodon{
			Command:        c.Command,
			Dir:            c.ArchiveDir,
			Account:        c.Account,
			IncludePrivate: c.IncludePrivate,
		})
	}
	if c := cfg.Bluesky; c != nil {
		s = append(s, &sources.Bluesky{
			Handle:      c.Handle,
			AppPassword: c.AppPassword,
			Archive:     c.Archive,
			UserAgent:   cfg.UserAgent,
		})
	}
	if c := cfg.HackerNews; c != nil {
		s = append(s, &sources.HackerNews{Username: c.Username, UserAgent: cfg.UserAgent})
	}
	if c := cfg.Bookmarks; c != nil {
		s = append(s, &sources.Bookmarks{File: c.File})
	}
	if c := cfg.Website; c != nil {
		s = append(s, &sources.Website{
			Seeds:     c.Seeds,
			Pages:     c.PagesRe,
			UserAgent: cfg.UserAgent,
		})
	}
	return s
}
