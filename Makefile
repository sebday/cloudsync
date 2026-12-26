BLOOD ?= $(shell command -v blood 2>/dev/null || echo $(HOME)/.blood/bin/blood)

.PHONY: check build test bench clean install

check:
	$(BLOOD) check

build:
	mkdir -p bin
	$(BLOOD) build --release --lto thin cli.main -o bin/evosync.tmp && mv -f bin/evosync.tmp bin/evosync

test:
	$(BLOOD) test

bench:
	$(BLOOD) bench

install: build
	mkdir -p $(HOME)/.local/bin $(HOME)/.config/systemd/user
	ln -sfn $(CURDIR)/bin/evosync $(HOME)/.local/bin/evosync
	if [ -L "$(HOME)/.config/systemd/user/evosync.service" ]; then \
		true; \
	else \
		ln -sfn $(CURDIR)/share/evosync.service $(HOME)/.config/systemd/user/evosync.service; \
	fi
	systemctl --user daemon-reload

clean:
	rm -rf bin/evosync bin/evosync.tmp .build
