BLOOD ?= $(shell command -v blood 2>/dev/null || echo $(HOME)/.blood/bin/blood)

.PHONY: check build test bench clean install

check:
	$(BLOOD) check

build:
	mkdir -p bin
	$(BLOOD) build --release --lto thin cli.main -o bin/evosync

test:
	$(BLOOD) test

bench:
	$(BLOOD) bench

install: build
	mkdir -p $(HOME)/.local/bin
	ln -sfn $(CURDIR)/bin/evosync $(HOME)/.local/bin/evosync
	install -Dm644 share/evosync.service $(HOME)/.config/systemd/user/evosync.service
	systemctl --user daemon-reload

clean:
	rm -rf bin/evosync .build
