# EvoSync

Native headless two-way Google Drive sync daemon and CLI written in [Blood](https://github.com/anomalyco/blood) (`0.0.21`). EvoSync keeps one or more local folders in sync with Google Drive, runs as a systemd user service, and exposes a JSON CLI consumed by the [sebday/evoshell](https://github.com/sebday/evoshell) bar popout.

The previous Go implementation is preserved on the [`go`](https://github.com/sebday/evosync/tree/go) branch.

![EvoSync panel](preview.png)

## Features

- **Native Google Drive v3 engine** over Blood `http.Client` (HTTP/2 + TLS 1.3), with true 128 KiB streaming downloads (on-the-fly MD5), TOCTOU-safe inline uploads, 8 MiB resumable chunked uploads across a 6-worker `PoolTasks` pool, and persistent Drive client caching
- **SQLite WAL sync state** (`bsqlite`) with indexed folder summaries, single-copy delta saves, automatic WAL checkpointing, and bounded event logs — drop-in compatible with existing `~/.local/state/evosync/drive.db`
- **Instant local change detection** via native recursive Linux `inotify` (`pkg/watch`) with 1500 ms debounce, targeted single-file sync, `std.os.utimens` mtime preservation, self-event suppression, and zero-row-load 30 s idle remote change polling
- **Multiple Drive accounts**, per-folder include/exclude, and relocated local folders (e.g. syncing `Videos` to a second drive)
- **Safety & formal verification**: delete cap (100), delete-vs-remote-edit race protection, true conflict preservation, Google abuse-blocked file isolation, `pkg/verify` finite-state model checking, shrinking property tests, `http.Client.Stub` + `MemFs` integration tests, and deterministic `SimClock` concurrency tests
- **Rotating structured logging** (`pkg/log`, 2 MiB max / 2 backups) and clean `SIGTERM`/`SIGINT` shutdown (`std.sys.Signals`)

## Layout

```
workspace.blood    Blood v0.0.21 workspace manifest (7 headless packages)
cli/               CLI & daemon entrypoint (bin/evosync)
config/            TOML config, account pairs, folder rules, OAuth token storage
drive/             Google Drive v3 HTTP/2 client, streaming upload/download, token refresh
state/             Pure-Blood SQLite (bsqlite) WAL state store & indexed folder queries
sync/              Two-way reconcile engine, conflict handling, worker pool, verify/PBT tests
watcher/           Recursive inotify local watcher (pkg/watch) with debounce & self-suppression
paths/             XDG config / state / runtime path resolution
share/             evosync.service systemd user unit
```

## Performance

Measured live on a 42,463-file / 1.15 TB Drive index (`--release --lto thin`):

| Metric | Value |
| --- | --- |
| **Daemon RSS** | **~57 MiB** |
| **`evosync status`** | **~3 ms** |
| **`evosync folders <pair>`** *(SQLite-indexed)* | **~62 ms** |
| **Graceful `SIGTERM` stop** | **~114 ms** |

## Requirements

- Linux with a systemd user session
- [Blood](https://github.com/anomalyco/blood) `0.0.21+`
- [rclone](https://rclone.org/) on `PATH` (only needed for initial browser OAuth sign-in via `evosync connect`)
- A Google account with Drive access

## Install

```bash
git clone https://github.com/sebday/evosync.git
cd evosync
make install
```

`make install` compiles `bin/evosync` with `blood build --release --lto thin`, symlinks `~/.local/bin/evosync`, and installs `share/evosync.service`.

## Development

```bash
make check   # blood check (typecheck, ownership & capability grants)
make test    # blood test (unit, Stub/MemFs, shrinking PBT, pkg/verify model check, SimClock)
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

## Companion Repos

- [sebday/evoshell](https://github.com/sebday/evoshell) — Hyprland desktop shell (hosts the EvoSync bar popout)
- [sebday/evoplayer](https://github.com/sebday/evoplayer) — Headless Blood music daemon & CLI
- [sebday/evotop](https://github.com/sebday/evotop) — Native multi-host GPU system monitor
- [sebday/dotfiles](https://github.com/sebday/dotfiles) — Personal Arch/Hyprland dotfiles

## License

MIT
