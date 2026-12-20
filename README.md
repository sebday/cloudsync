# CloudSync

rclone-backed Google Drive sync for this machine.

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
bin/cloudsync folders home
bin/cloudsync set-folder home Videos path /mnt/external/Videos
```

A settings row can link a root folder to another local path, and a relocated folder can be linked back to the account root. The old folder stays where it is. The account sync leaves a relocated folder out, and CloudSync syncs the new path with the matching Drive folder.

`bootstrap` is the first two-way sync. It refuses to run while Insync is still running.
