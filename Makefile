VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
# WEB_URL is the web app the program opens and fetches plans from. For a test
# copy of the web app, use make build WEB_URL=http://localhost:PORT or --web.
WEB_URL ?= https://plan.pid1.io
LDFLAGS := -s -w -X main.version=$(VERSION) -X main.webURL=$(WEB_URL)
PLATFORMS := linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64

.PHONY: build test vet dist clean

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o pid1plan ./cmd/pid1plan

test: vet
	go test ./...

vet:
	go vet ./...

dist:
	@mkdir -p dist
	@for p in $(PLATFORMS); do \
		os=$${p%/*}; arch=$${p#*/}; ext=; [ $$os = windows ] && ext=.exe; \
		echo "building $$os/$$arch"; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags "$(LDFLAGS)" \
			-o dist/pid1plan-$$os-$$arch$$ext ./cmd/pid1plan || exit 1; \
	done

clean:
	rm -rf dist pid1plan
