.PHONY: build test up down logs update

build:
	go build -tags fts5 -o search .

test:
	go vet -tags fts5 ./...
	go test -tags fts5 ./...

# Start the web server and daily updates, rebuilding the image if needed
up:
	docker compose up -d --build

down:
	docker compose down

logs:
	docker compose logs -f --tail 100

# Update now instead of waiting. Requires "make up" first.
update:
	docker compose exec update search update
