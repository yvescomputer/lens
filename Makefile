VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS = -s -w -X main.version=$(VERSION)

.PHONY: all build web server cli test vet e2e run docker clean

all: build

build: web server cli

# The server embeds the web app, so this must run before "server" for a complete build.
web:
	cd web && pnpm install --frozen-lockfile && pnpm build
	find internal/webui/dist -mindepth 1 ! -name .gitkeep -delete
	cp -r web/dist/. internal/webui/dist/

# The server needs cgo for DuckDB.
server:
	CGO_ENABLED=1 go build -trimpath -ldflags '$(LDFLAGS)' -o bin/lensd ./cmd/lensd

cli:
	CGO_ENABLED=0 go build -trimpath -ldflags '$(LDFLAGS)' -o bin/lens ./cmd/lens

vet:
	test -z "$$(gofmt -l cmd docs internal skills test)"
	go vet ./...

test: vet
	go test -race ./...

# Starts a real server on 127.0.0.1 and uses it the way people and agents do.
e2e: server
	LENSD=$(CURDIR)/bin/lensd go test -tags e2e -count=1 -v ./test/...

# A development server at http://localhost:8080 that prints mails, with their codes, to the terminal.
run: server
	@mkdir -p .secrets
	@test -f .secrets/root.key || bin/lensd keygen .secrets/root.key
	LENS_ROOT_KEY_FILE=.secrets/root.key LENS_DATA=data LENS_MAIL_MODE=log bin/lensd

docker:
	docker build --build-arg VERSION=$(VERSION) -t lens .

clean:
	rm -rf bin web/dist
	find internal/webui/dist -mindepth 1 ! -name .gitkeep -delete
