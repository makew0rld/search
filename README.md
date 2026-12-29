# Personal search engine

This is a personal search engine I developed in Go.

It searches every page I've linked to or bookmarked. Links come from sources,
which can each be enabled in the config file:

- **mastodon**: links in posts, boosts, and bookmarks
- **bluesky**: links in posts, reposts, and bookmarks
- **hackernews**: submissions, their discussions, and links in comments
- **bookmarks**: an HTML file of bookmarks exported from a browser
- **website**: pages of a personal website, along with the links in them

Everything is stored in a SQLite database, with a web server to search it.

![screenshot of search results](./screenshot.png)

This project was inspired by [technomancy search](https://search.technomancy.us/).

This is solely a personal project, made for my own setup.

## Usage

Everything needed is in the Docker image.

```bash
# Set up a config
cp config.example.toml config.toml
# Edit as desired, and edit the paths and port in compose.yaml too

# Only for the Mastodon source, if ~/mastodon isn't set up already
docker compose run --rm -w /mastodon --entrypoint mastodon-archive update login user@example.com

# Start the web server and daily updates
make up
```

Other useful commands:

```bash
# See how updates are going
make logs

# Update now, optionally only from some sources
make update
docker compose exec update search update mastodon

# Crawl a page again, replacing the saved copy
docker compose exec update search crawl https://example.com/
```

There is no login, so it's only published on localhost. To reach it over
Tailscale, run `tailscale serve --bg 8012`.

## Data

- `data/search.db` has the text of all pages, and the search index. It can't be
  fully recreated, since pages go offline, so back it up.
- `~/mastodon` has the Mastodon archive, a JSON file made by
  [`mastodon-archive`](https://github.com/kensanata/mastodon-archive).
  Posts deleted from the server stay in it.
- `data/bluesky.db` has the original JSON of all Bluesky posts. Deleted posts stay
  in it too.

Pages are only crawled once, except for the pages of the website source, which
are refreshed on every update. Failed crawls are tried on three updates in
total. After that, the text from the link preview is still searchable.

## Development

`make build` and `make test` require Go and a C compiler.

## License

This project is licensed under the MIT license.
