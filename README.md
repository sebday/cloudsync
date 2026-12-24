# EvoSync

Native two-way Google Drive sync daemon and CLI written in [Blood](https://github.com/anomalyco/blood) (`0.0.21`). EvoSync keeps one or more local folders in sync with Google Drive, runs as a systemd user service, and exposes a JSON CLI for status, pause, and folder management.

![EvoSync panel](preview.png)

## Features

- **Native Google Drive v3 engine** over Blood `http.Client` (HTTP/2 + TLS 1.3), with true 128 KiB streaming downloads (on-the-fly MD5) and 8 MiB resumable chunked uploads across a 6-worker `PoolTasks` pool
- **SQLite WAL sync state** (`bsqlite`) with delta saves, automatic WAL checkpointing, and bounded event logs — 100% compatible with existing `~/.local/state/evosync/drive.db`
- **Instant local change detection** via native recursive Linux `inotify` (`pkg/watch`) with 1500ms debounce, self-event suppression, and zero-row-load 30s idle remote change polling
- **Multiple Drive accounts**, per-folder include/exclude, and relocated local folders (e.g. syncing `Videos` to a second drive)
- **Safety & formal verification**: delete cap (100), delete-vs-remote-edit race protection, true conflict preservation, Google abuse-blocked file isolation, `pkg/verify` finite-state model checking, shrinking property tests, and deterministic `SimClock` concurrency tests
- **Rotating structured logging** (`pkg/log`, 2 MiB max / 2 backups) and clean `SIGTERM`/`SIGINT` shutdown (`std.sys.Signals`)

## Requirements

- Linux with a systemd user session
- [Blood](https://github.com/anomalyco/blood) `0.0.21`
- [rclone](https://rclone.org/) on `PATH` (only needed for initial browser OAuth sign-in via `evosync connect`)
- A Google account with Drive access

## Install

```bash
git clone https://github.com/sebday/evosync.git
cd evosync
make install
```

`make install` compiles `bin/evosync` with `blood build --release --lto thin`, symlinks `~/.local/bin/evosync`, and installs the user service.

## Development

```bash
make check   # blood check
make test    # blood test (unit, property, model check, deterministic SimClock)
make bench   # blood bench (streaming MD5 & URL encoding)
make build   # blood build --release --lto thin
```

## Setup

```bash
evosync set-client YOUR_CLIENT_ID YOUR_CLIENT_SECRET
evosync add Home ~/GoogleDrive
evosync connect home
evosync dry-run home
evosync bootstrap home
evosync start
systemctl --user enable evosync
```

Config and OAuth tokens live in `~/.config/evosync/`. Logs and SQLite sync state live in `~/.local/state/evosync/`.

## Commands

```bash
evosync status
evosync start
evosync stop
evosync add Home ~/GoogleDrive
evosync remove home
evosync connect home
evosync pause [pair]
evosync resume [pair]
evosync sync [pair]
evosync dry-run [pair]
evosync bootstrap [pair]
evosync folders <pair>
evosync set-folder <pair> <folder> include|exclude|path [dir|default]
evosync set-root <pair> <dir>
evosync set-engine <pair> drive|bisync
evosync open [pair]
```

## License

MIT
