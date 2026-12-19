GO ?= $(shell command -v go 2>/dev/null || echo mise exec go -- go)

.PHONY: build test clean install

build:
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags='-s -w' -o bin/cloudsync ./cmd/cloudsync

test:
	$(GO) test ./...

install: build
	install -Dm755 bin/cloudsync $(HOME)/.local/bin/cloudsync
	install -Dm644 share/cloudsync.service $(HOME)/.config/systemd/user/cloudsync.service
	systemctl --user daemon-reload

clean:
	rm -f bin/cloudsync
