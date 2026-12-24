# EvoSync

Two-way Google Drive sync built on rclone. EvoSync keeps one or more local folders in sync with Drive, runs as a user service, and exposes a small CLI for status, pause, and folder settings.

![EvoSync panel](preview.png)

## Features

- Two-way sync with `rclone bisync`
- Multiple Drive accounts, each with its own local folder
- Include or exclude top-level Drive folders
- Point a Drive folder at another local path without moving the old copy
- Pause sync globally or per account
- Google Docs stay in Drive; local shortcut files are left untouched

## Requirements

- Linux with a systemd user session
- Go 1.26 or newer
- [rclone](https://rclone.org/) on `PATH`, or at `~/.local/bin/rclone`
- A Google account with Drive access

rclone can sign in with its shared Google client. A personal OAuth client is more reliable for regular use. Create a Desktop app client in Google Cloud, enable the Drive API, then save the client ID and secret with `evosync set-client`.

## Install

```bash
git clone https://github.com/sebday/evosync.git
cd evosync
make install
```

`make install` builds the binary, installs it to `~/.local/bin/evosync`, and installs the user service. The service file currently starts `~/Projects/evosync/bin/evosync`. Clone the repo there, or edit `~/.config/systemd/user/evosync.service` to match your checkout.

## Setup

The first command that needs config writes `~/.config/evosync/config.json` with no accounts. Add each Google Drive account you want to sync, then sign in. Google’s sign-in page is where you choose the account.

```bash
evosync set-client YOUR_CLIENT_ID YOUR_CLIENT_SECRET
evosync add Home ~/GoogleDrive
evosync connect home
evosync dry-run home
evosync bootstrap home
evosync start
systemctl --user enable evosync
```

`evosync add <name> [local-folder]` creates the account entry and local folder. If you omit the folder, the first account uses `~/GoogleDrive`. After sign-in, EvoSync stores the Google email for that account. Add more accounts the same way. `evosync remove <id>` drops an account from the config and leaves the local folder in place.

`bootstrap` is the first two-way sync. Stop the daemon before running it. Live sync stays off for an account until that account has been bootstrapped.

Config and rclone credentials live in `~/.config/evosync/`. Logs and sync state live in `~/.local/state/evosync/`.

## Commands

```bash
evosync status
evosync start
evosync stop
evosync add Home ~/GoogleDrive
evosync remove home
evosync connect home
evosync pause
evosync resume
evosync pause home
evosync resume home
evosync sync
evosync folders home
evosync set-folder home Videos exclude
evosync set-folder home Videos include
evosync set-folder home Videos path /mnt/external/Videos
evosync set-folder home Videos path default
evosync open home
```

`set-folder ... path` changes the local folder EvoSync syncs for that Drive folder. The previous folder is left in place. `path default` links it back under the account folder.

## Notes

- Drive deletes go to Google Drive trash. Local deletes are permanent.
- If Google refuses a file as malware or spam, EvoSync skips that file and keeps syncing the rest. The skipped path is stored in the sync state, not in the account filters.
- Changing included or excluded folders triggers a resync on the next pass for that account.
- Stop any other two-way Drive client for the same folders before bootstrap or live sync.
- `evosync status` prints JSON for panels and scripts.

## License

MIT
