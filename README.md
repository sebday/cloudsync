# CloudSync

rclone-backed Google Drive sync for this machine. The EvoShell panel lives in `~/Projects/hyprdots/evoshell/modules/cloudsync`.

![CloudSync panel](preview.png)

## What it syncs

| Pair | Account | Local folder |
|---|---|---|
| `home` | `sebday@gmail.com` | `/mnt/googlehome` |
| `work` | `seb@day.marketing` | `/home/seb/GoogleWork` |

Google Docs stay in Drive. Local `.gdoc` / `.gsheet` / `.gdsheet` shortcuts are kept, matching Insync.

## Build

```bash
make
make install
```

## Commands

```bash
bin/cloudsync status
bin/cloudsync connect home
bin/cloudsync connect work
bin/cloudsync dry-run
bin/cloudsync bootstrap
bin/cloudsync start
bin/cloudsync pause
bin/cloudsync resume
```

`bootstrap` is the first two-way sync. It refuses to run while Insync is still running.
