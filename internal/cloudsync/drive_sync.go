package cloudsync

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	defaultDriveMaxDeletes  = 100
	defaultDriveConcurrency = 6
	checkpointInterval      = 25
)

type DriveSyncOptions struct {
	DryRun      bool
	RemoteOnly  bool
	Concurrency int
	MaxDeletes  int
	Hostname    string
	Now         func() time.Time
	OnActivity  func(files []map[string]any)
	OnEvent     func(action, relPath string)
	CheckStop   func() bool
}

type DriveSyncReport struct {
	Initial    bool     `json:"initial"`
	Adopted    int      `json:"adopted"`
	Downloaded int      `json:"downloaded"`
	Uploaded   int      `json:"uploaded"`
	Moved      int      `json:"moved"`
	Trashed    int      `json:"trashed"`
	Conflicts  int      `json:"conflicts"`
	Actions    []string `json:"actions,omitempty"`
}

type localEntry struct {
	RelPath  string
	FullPath string
	IsDir    bool
	Size     int64
	ModTime  int64
	Inode    uint64
}

func SyncDrivePair(ctx context.Context, client DriveClient, pair Pair, opts DriveSyncOptions) (DriveSyncReport, error) {
	if opts.MaxDeletes <= 0 {
		opts.MaxDeletes = defaultDriveMaxDeletes
	}
	if opts.Concurrency <= 0 {
		opts.Concurrency = defaultDriveConcurrency
	}
	if opts.DryRun {
		opts.Concurrency = 1
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Hostname == "" {
		h, _ := os.Hostname()
		opts.Hostname = firstNonEmpty(h, "local")
	}
	if st, err := os.Stat(pair.Local); err != nil || !st.IsDir() {
		return DriveSyncReport{}, fmt.Errorf("%s is not mounted", pair.Local)
	}
	state, err := LoadDriveState(pair.ID)
	if err != nil {
		return DriveSyncReport{}, fmt.Errorf("load drive state: %w", err)
	}
	if state.ChangeToken == "" || state.RootID == "" {
		return syncDriveInitial(ctx, client, pair, state, opts)
	}
	return syncDriveIncremental(ctx, client, pair, state, opts)
}

func syncDriveInitial(
	ctx context.Context,
	client DriveClient,
	pair Pair,
	state *DriveState,
	opts DriveSyncOptions,
) (DriveSyncReport, error) {
	report := DriveSyncReport{Initial: true}
	rootID, err := client.GetRootID(ctx)
	if err != nil {
		return report, fmt.Errorf("get drive root: %w", err)
	}
	startToken, err := client.GetStartPageToken(ctx)
	if err != nil {
		return report, fmt.Errorf("get drive startPageToken: %w", err)
	}
	remoteFiles, err := client.ListAllFiles(ctx)
	if err != nil {
		return report, fmt.Errorf("list drive files: %w", err)
	}
	state.RootID = rootID
	state.Items = map[string]*DriveItem{}

	remoteByPath, remoteDirs := resolveRemoteTree(rootID, remoteFiles, pair)
	localByPath, _, err := scanLocalTree(pair)
	if err != nil {
		return report, fmt.Errorf("scan local tree: %w", err)
	}

	// 1. Track remote directories and ensure local directories exist.
	dirPaths := make([]string, 0, len(remoteDirs))
	for rel := range remoteDirs {
		dirPaths = append(dirPaths, rel)
	}
	sort.Strings(dirPaths)
	for _, rel := range dirPaths {
		if shouldStop(ctx, opts) {
			return report, ctx.Err()
		}
		rf := remoteDirs[rel]
		full := localPathForRel(pair, rel)
		if !opts.DryRun {
			if err := os.MkdirAll(full, 0o755); err != nil {
				return report, err
			}
			state.Items[rf.ID] = driveItemFromRemote(rf, rel, 0, 0, 0, opts.Now())
		}
	}

	// 2. Adopt matching local files, download missing remote files, handle Google Docs shortcuts.
	remotePaths := make([]string, 0, len(remoteByPath))
	for rel := range remoteByPath {
		remotePaths = append(remotePaths, rel)
	}
	sort.Strings(remotePaths)

	mutations := 0
	handledLocal := map[string]bool{}
	var pendingDownloads []driveDownloadJob
	for _, rel := range remotePaths {
		if shouldStop(ctx, opts) {
			break
		}
		rf := remoteByPath[rel]
		if rf.IsGoogleDoc() {
			if !opts.DryRun {
				if err := writeGoogleDocShortcut(pair, rel, rf); err != nil {
					return report, err
				}
			}
			continue
		}
		if rf.IsShortcutOrVirtual() {
			continue
		}
		full := localPathForRel(pair, rel)
		loc, hasLocal := localByPath[rel]
		if hasLocal && !loc.IsDir {
			handledLocal[rel] = true
			same := false
			if loc.Size == rf.Size {
				// Fast-adopt existing files >= 256 KiB when exact size and mtime match within 2s,
				// avoiding hour-long reads over terabytes of already-synced media on spinning HDDs.
				// Smaller files (and any file whose mtime differs) are always MD5-verified.
				const fastAdoptMinBytes = 256 << 10
				if loc.Size >= fastAdoptMinBytes && !rf.ModTime().IsZero() {
					diff := loc.ModTime - rf.ModTime().UnixNano()
					if diff < 0 {
						diff = -diff
					}
					if diff <= int64(2*time.Second) {
						same = true
					}
				}
				if !same && rf.MD5Checksum != "" {
					md5sum, err := fileMD5(full)
					if err != nil {
						return report, err
					}
					same = strings.EqualFold(md5sum, rf.MD5Checksum)
				}
			}
			if same {
				report.Adopted++
				recordAction(&report, opts, "adopt", rel)
				if !opts.DryRun {
					state.Items[rf.ID] = driveItemFromRemote(rf, rel, loc.Size, loc.ModTime, loc.Inode, opts.Now())
					mutations++
				}
				continue
			}
			// Different content at same path during initial adoption: preserve local as conflict copy, then download Drive version.
			report.Conflicts++
			conflictFull := conflictPath(full, opts.Hostname, opts.Now())
			recordAction(&report, opts, "conflict", rel)
			if !opts.DryRun {
				if err := os.Rename(full, conflictFull); err != nil {
					return report, err
				}
				// Upload the preserved local conflict copy as a new file.
				conflictRel := relPathWithNewBase(rel, filepath.Base(conflictFull))
				if err := uploadNewLocalFile(ctx, client, pair, state, conflictRel, conflictFull, opts); err != nil {
					return report, err
				}
				if err := downloadAndRecord(ctx, client, pair, state, rf, rel, opts); err != nil {
					return report, err
				}
				mutations++
			}
			continue
		}

		// Missing locally -> queue for concurrent download.
		if blockedFile(pair.ID, rel) {
			continue
		}
		report.Downloaded++
		recordAction(&report, opts, "download", rel)
		if !opts.DryRun {
			pendingDownloads = append(pendingDownloads, driveDownloadJob{rf: rf, rel: rel})
		}
	}

	if len(pendingDownloads) > 0 && !opts.DryRun && !shouldStop(ctx, opts) {
		if err := runDownloadPool(ctx, client, pair, state, pendingDownloads, &mutations, opts); err != nil {
			return report, err
		}
	}

	// 3. Upload local-only directories and files to Drive.
	localPaths := make([]string, 0, len(localByPath))
	for rel := range localByPath {
		localPaths = append(localPaths, rel)
	}
	sort.Strings(localPaths)

	var pendingUploads []driveUploadJob
	for _, rel := range localPaths {
		if shouldStop(ctx, opts) {
			break
		}
		loc := localByPath[rel]
		if loc.IsDir {
			if _, exists := remoteDirs[rel]; exists {
				continue
			}
			if !opts.DryRun {
				if _, err := ensureRemoteDir(ctx, client, state, rel, opts.Now()); err != nil {
					return report, err
				}
			}
			continue
		}
		if handledLocal[rel] {
			continue
		}
		report.Uploaded++
		recordAction(&report, opts, "upload", rel)
		if !opts.DryRun {
			parentID, err := ensureRemoteDir(ctx, client, state, parentOfRel(rel), opts.Now())
			if err != nil {
				return report, err
			}
			pendingUploads = append(pendingUploads, driveUploadJob{rel: rel, full: loc.FullPath, parentID: parentID})
		}
	}

	if len(pendingUploads) > 0 && !opts.DryRun && !shouldStop(ctx, opts) {
		if err := runUploadPool(ctx, client, pair, state, pendingUploads, &mutations, opts); err != nil {
			return report, err
		}
	}

	if !opts.DryRun && !shouldStop(ctx, opts) {
		state.ChangeToken = startToken
		if err := SaveDriveState(pair.ID, state); err != nil {
			return report, err
		}
		_ = MarkBootstrapped(pair.ID)
	}
	return report, nil
}

func syncDriveIncremental(
	ctx context.Context,
	client DriveClient,
	pair Pair,
	state *DriveState,
	opts DriveSyncOptions,
) (DriveSyncReport, error) {
	report := DriveSyncReport{}
	changes, newToken, err := client.ListChanges(ctx, state.ChangeToken)
	if err != nil {
		return report, fmt.Errorf("list drive changes: %w", err)
	}

	// Remote-only poll: if Drive reports zero changes (or only echoes of our own
	// uploads/moves already recorded in state), return immediately with ZERO disk reads!
	if opts.RemoteOnly {
		hasRealChange := false
		for _, ch := range changes {
			if !isEchoChange(state, ch) {
				hasRealChange = true
				break
			}
		}
		if !hasRealChange {
			if !opts.DryRun && newToken != "" && newToken != state.ChangeToken {
				state.ChangeToken = newToken
				if err := SaveDriveState(pair.ID, state); err != nil {
					return report, err
				}
			}
			return report, nil
		}
	}

	localByPath, localByInode, err := scanLocalTree(pair)
	if err != nil {
		return report, fmt.Errorf("scan local tree: %w", err)
	}

	// Build folder ID -> relPath map, incorporating any newly changed/renamed folders first.
	folderMap := map[string]DriveFile{}
	for _, it := range state.Items {
		if it.IsDir {
			folderMap[it.ID] = DriveFile{
				ID:       it.ID,
				Name:     it.Name,
				MimeType: driveFolderMime,
				Parents:  nonEmptySlice(it.ParentID),
			}
		}
	}
	latestChange := map[string]DriveChange{}
	for _, ch := range changes {
		latestChange[ch.FileID] = ch
		if ch.Removed || ch.File == nil || ch.File.Trashed {
			delete(folderMap, ch.FileID)
		} else if ch.File.IsDir() {
			folderMap[ch.FileID] = *ch.File
		}
	}

	resolveParentRel := func(parents []string) (string, bool) {
		if len(parents) == 0 {
			return "", false
		}
		cur := parents[0]
		var segs []string
		seen := map[string]bool{}
		for cur != state.RootID {
			if cur == "" || seen[cur] {
				return "", false
			}
			seen[cur] = true
			dir, ok := folderMap[cur]
			if !ok {
				return "", false
			}
			segs = append([]string{dir.Name}, segs...)
			if len(dir.Parents) == 0 {
				return "", false
			}
			cur = dir.Parents[0]
		}
		return strings.Join(segs, "/"), true
	}

	remoteTouchedIDs := map[string]bool{}
	remoteTouchedPaths := map[string]bool{}
	mutations := 0

	// Separate directory changes (process first) from file changes.
	var dirChanges, fileChanges []DriveChange
	for _, ch := range latestChange {
		if ch.File != nil && ch.File.IsDir() {
			dirChanges = append(dirChanges, ch)
		} else {
			fileChanges = append(fileChanges, ch)
		}
	}
	sort.Slice(dirChanges, func(i, j int) bool { return dirChanges[i].FileID < dirChanges[j].FileID })
	sort.Slice(fileChanges, func(i, j int) bool { return fileChanges[i].FileID < fileChanges[j].FileID })

	// 1. Remote directory changes (creates / renames / deletes).
	for _, ch := range dirChanges {
		if shouldStop(ctx, opts) {
			return report, ctx.Err()
		}
		remoteTouchedIDs[ch.FileID] = true
		existing := state.Items[ch.FileID]
		if ch.Removed || ch.File == nil || ch.File.Trashed {
			if existing != nil && !opts.DryRun {
				full := localPathForRel(pair, existing.RelPath)
				_ = os.Remove(full) // only removes if empty
				delete(state.Items, ch.FileID)
				mutations++
			}
			continue
		}
		parentRel, ok := resolveParentRel(ch.File.Parents)
		if !ok {
			continue
		}
		newRel := joinRel(parentRel, ch.File.Name)
		if excludedPath(pair, newRel) || driveIgnored(newRel) {
			continue
		}
		if existing != nil && existing.RelPath != newRel {
			oldFull := localPathForRel(pair, existing.RelPath)
			newFull := localPathForRel(pair, newRel)
			report.Moved++
			recordAction(&report, opts, "move-local-dir", existing.RelPath+" -> "+newRel)
			if !opts.DryRun {
				if _, err := os.Stat(oldFull); err == nil {
					_ = os.MkdirAll(filepath.Dir(newFull), 0o755)
					_ = os.Rename(oldFull, newFull)
				}
				updateChildPaths(state, existing.RelPath, newRel)
				existing.RelPath = newRel
				existing.Name = ch.File.Name
				existing.ParentID = firstParent(ch.File.Parents)
				mutations++
			}
		} else if existing == nil {
			if !opts.DryRun {
				_ = os.MkdirAll(localPathForRel(pair, newRel), 0o755)
				state.Items[ch.FileID] = driveItemFromRemote(*ch.File, newRel, 0, 0, 0, opts.Now())
				mutations++
			}
		}
	}

	// Refresh local scan if directories moved.
	if mutations > 0 && !opts.DryRun {
		localByPath, localByInode, err = scanLocalTree(pair)
		if err != nil {
			return report, err
		}
	}

	// 2. Remote file changes (Insync rules for remote-moved/edited/deleted/new files).
	var pendingDownloads []driveDownloadJob
	for _, ch := range fileChanges {
		if shouldStop(ctx, opts) {
			return report, ctx.Err()
		}
		existing := state.Items[ch.FileID]

		// Remote deleted / trashed.
		if ch.Removed || ch.File == nil || ch.File.Trashed {
			remoteTouchedIDs[ch.FileID] = true
			if existing == nil || existing.IsDir {
				continue
			}
			remoteTouchedPaths[existing.RelPath] = true
			full := localPathForRel(pair, existing.RelPath)
			loc, hasLocal := localByPath[existing.RelPath]
			if hasLocal && !loc.IsDir {
				dirty, err := isLocalDirty(loc, existing)
				if err != nil {
					return report, err
				}
				if dirty {
					// Keep local edit; drop old tracking so Step 3 uploads it as a new file.
					if !opts.DryRun {
						delete(state.Items, ch.FileID)
						delete(remoteTouchedPaths, existing.RelPath)
					}
					continue
				}
				recordAction(&report, opts, "delete-local", existing.RelPath)
				if !opts.DryRun {
					_ = os.Remove(full)
					delete(localByPath, existing.RelPath)
					delete(state.Items, ch.FileID)
					mutations++
				}
			} else if !opts.DryRun {
				delete(state.Items, ch.FileID)
				mutations++
			}
			continue
		}

		rf := *ch.File
		parentRel, ok := resolveParentRel(rf.Parents)
		if !ok {
			continue
		}
		newRel := joinRel(parentRel, rf.Name)
		if excludedPath(pair, newRel) || driveIgnored(newRel) {
			if existing != nil && !opts.DryRun {
				delete(state.Items, ch.FileID)
			}
			continue
		}
		if rf.IsGoogleDoc() {
			if !opts.DryRun {
				_ = writeGoogleDocShortcut(pair, newRel, rf)
			}
			continue
		}
		if rf.IsShortcutOrVirtual() {
			continue
		}

		// Handle remote rename/move first.
		if existing != nil && existing.RelPath != newRel {
			remoteTouchedIDs[ch.FileID] = true
			remoteTouchedPaths[newRel] = true
			remoteTouchedPaths[existing.RelPath] = true
			oldFull := localPathForRel(pair, existing.RelPath)
			newFull := localPathForRel(pair, newRel)
			report.Moved++
			recordAction(&report, opts, "move-local", existing.RelPath+" -> "+newRel)
			if !opts.DryRun {
				if _, err := os.Stat(oldFull); err == nil {
					_ = os.MkdirAll(filepath.Dir(newFull), 0o755)
					if err := os.Rename(oldFull, newFull); err == nil {
						if loc, ok := localByPath[existing.RelPath]; ok {
							loc.RelPath = newRel
							loc.FullPath = newFull
							delete(localByPath, existing.RelPath)
							localByPath[newRel] = loc
						}
					}
				}
				existing.RelPath = newRel
				existing.Name = rf.Name
				existing.ParentID = firstParent(rf.Parents)
				mutations++
			}
		}

		// Did remote content change (or is this a brand-new remote file)?
		contentChanged := existing == nil ||
			(rf.MD5Checksum != "" && !strings.EqualFold(rf.MD5Checksum, existing.RemoteMD5)) ||
			(rf.Version != 0 && rf.Version != existing.RemoteVersion && rf.MD5Checksum == "")

		if !contentChanged && existing != nil {
			// Echo of our own earlier upload or metadata-only touch: update version metadata,
			// but do NOT block Step 3 from seeing a fresh local edit on this path!
			if !opts.DryRun {
				existing.RemoteVersion = rf.Version
				existing.HeadRevID = rf.HeadRevisionID
			}
			continue
		}

		remoteTouchedIDs[ch.FileID] = true
		remoteTouchedPaths[newRel] = true
		if existing != nil {
			remoteTouchedPaths[existing.RelPath] = true
		}

		full := localPathForRel(pair, newRel)
		loc, hasLocal := localByPath[newRel]
		if existing != nil && hasLocal && !loc.IsDir {
			dirty, err := isLocalDirty(loc, existing)
			if err != nil {
				return report, err
			}
			if dirty {
				// TRUE CONFLICT: both local file and remote revision changed since last sync.
				report.Conflicts++
				conflictFull := conflictPath(full, opts.Hostname, opts.Now())
				recordAction(&report, opts, "conflict", newRel)
				if !opts.DryRun {
					if err := os.Rename(full, conflictFull); err != nil {
						return report, err
					}
					conflictRel := relPathWithNewBase(newRel, filepath.Base(conflictFull))
					if err := uploadNewLocalFile(ctx, client, pair, state, conflictRel, conflictFull, opts); err != nil {
						return report, err
					}
					if err := downloadAndRecord(ctx, client, pair, state, rf, newRel, opts); err != nil {
						return report, err
					}
					mutations++
				}
				continue
			}
		} else if existing == nil && hasLocal && !loc.IsDir {
			md5sum, err := fileMD5(full)
			if err != nil {
				return report, err
			}
			if loc.Size == rf.Size && rf.MD5Checksum != "" && strings.EqualFold(md5sum, rf.MD5Checksum) {
				report.Adopted++
				recordAction(&report, opts, "adopt", newRel)
				if !opts.DryRun {
					state.Items[rf.ID] = driveItemFromRemote(rf, newRel, loc.Size, loc.ModTime, loc.Inode, opts.Now())
					mutations++
				}
				continue
			}
			report.Conflicts++
			conflictFull := conflictPath(full, opts.Hostname, opts.Now())
			recordAction(&report, opts, "conflict", newRel)
			if !opts.DryRun {
				if err := os.Rename(full, conflictFull); err != nil {
					return report, err
				}
				conflictRel := relPathWithNewBase(newRel, filepath.Base(conflictFull))
				if err := uploadNewLocalFile(ctx, client, pair, state, conflictRel, conflictFull, opts); err != nil {
					return report, err
				}
				if err := downloadAndRecord(ctx, client, pair, state, rf, newRel, opts); err != nil {
					return report, err
				}
				mutations++
			}
			continue
		}

		// Local clean or missing -> queue remote revision download!
		if blockedFile(pair.ID, newRel) {
			continue
		}
		report.Downloaded++
		recordAction(&report, opts, "download", newRel)
		if !opts.DryRun {
			pendingDownloads = append(pendingDownloads, driveDownloadJob{rf: rf, rel: newRel})
		}
	}

	if len(pendingDownloads) > 0 && !opts.DryRun && !shouldStop(ctx, opts) {
		if err := runDownloadPool(ctx, client, pair, state, pendingDownloads, &mutations, opts); err != nil {
			return report, err
		}
	}

	// On RemoteOnly polls, stop after applying remote changes (inotify handles local edits).
	if opts.RemoteOnly {
		if !opts.DryRun && !shouldStop(ctx, opts) {
			state.ChangeToken = newToken
			if err := SaveDriveState(pair.ID, state); err != nil {
				return report, err
			}
		}
		return report, nil
	}

	// 3. Local changes: renames/moves (by inode), edits, deletes, and new files.
	byRel := state.ByRelPath()
	renamedInodes := map[uint64]string{} // inode -> new relPath
	var missingItems []*DriveItem

	for _, it := range state.Items {
		if it.IsDir || remoteTouchedIDs[it.ID] {
			continue
		}
		if excludedPath(pair, it.RelPath) {
			continue
		}
		if _, exists := localByPath[it.RelPath]; exists {
			continue
		}
		// File vanished from its tracked path: check if its inode moved to a new path!
		if it.LocalInode != 0 {
			if movedLoc, ok := localByInode[it.LocalInode]; ok && !movedLoc.IsDir && byRel[movedLoc.RelPath] == nil {
				renamedInodes[it.LocalInode] = movedLoc.RelPath
				report.Moved++
				recordAction(&report, opts, "move-remote", it.RelPath+" -> "+movedLoc.RelPath)
				if !opts.DryRun {
					parentRel := parentOfRel(movedLoc.RelPath)
					newParentID, err := ensureRemoteDir(ctx, client, state, parentRel, opts.Now())
					if err != nil {
						return report, err
					}
					removeParent := ""
					if it.ParentID != newParentID {
						removeParent = it.ParentID
					}
					addParent := ""
					if it.ParentID != newParentID {
						addParent = newParentID
					}
					updated, err := client.MoveRenameFile(ctx, it.ID, filepath.Base(movedLoc.RelPath), addParent, removeParent)
					if err != nil {
						return report, err
					}
					delete(byRel, it.RelPath)
					it.RelPath = movedLoc.RelPath
					it.Name = updated.Name
					it.ParentID = newParentID
					it.RemoteVersion = updated.Version
					it.HeadRevID = updated.HeadRevisionID
					byRel[it.RelPath] = it
					mutations++
				}
				continue
			}
		}
		missingItems = append(missingItems, it)
	}

	// Safety check on deletes before trashing anything on Drive.
	if len(missingItems) > opts.MaxDeletes {
		return report, fmt.Errorf("refusing to trash %d deleted files (cap %d); check mount %s", len(missingItems), opts.MaxDeletes, pair.Local)
	}
	sort.Slice(missingItems, func(i, j int) bool { return missingItems[i].RelPath < missingItems[j].RelPath })
	for _, it := range missingItems {
		if shouldStop(ctx, opts) {
			break
		}
		// Pre-check remote version before trashing: if Drive moved ahead, re-download instead!
		meta, err := client.GetFileMeta(ctx, it.ID)
		if err == nil && !meta.Trashed && meta.Version != 0 && meta.Version != it.RemoteVersion {
			if blockedFile(pair.ID, it.RelPath) {
				continue
			}
			report.Downloaded++
			recordAction(&report, opts, "download", it.RelPath)
			if !opts.DryRun {
				if err := downloadAndRecord(ctx, client, pair, state, meta, it.RelPath, opts); err != nil {
					return report, err
				}
				mutations++
			}
			continue
		}
		report.Trashed++
		recordAction(&report, opts, "trash", it.RelPath)
		if !opts.DryRun {
			if err := client.TrashFile(ctx, it.ID); err != nil {
				return report, err
			}
			delete(state.Items, it.ID)
			mutations++
		}
	}

	// Local edits on tracked files + brand-new local files.
	localPaths := make([]string, 0, len(localByPath))
	for rel := range localByPath {
		localPaths = append(localPaths, rel)
	}
	sort.Strings(localPaths)

	var pendingUploads []driveUploadJob
	for _, rel := range localPaths {
		if shouldStop(ctx, opts) {
			break
		}
		loc := localByPath[rel]
		if loc.IsDir {
			if byRel[rel] == nil && !opts.DryRun {
				if _, err := ensureRemoteDir(ctx, client, state, rel, opts.Now()); err != nil {
					return report, err
				}
			}
			continue
		}
		if remoteTouchedPaths[rel] {
			continue
		}
		if tracked := byRel[rel]; tracked != nil {
			dirty, err := isLocalDirty(loc, tracked)
			if err != nil {
				return report, err
			}
			if !dirty {
				// Keep cached local stat fresh when content is identical.
				if !opts.DryRun && (tracked.LocalModTime != loc.ModTime || tracked.LocalInode != loc.Inode) {
					tracked.LocalSize = loc.Size
					tracked.LocalModTime = loc.ModTime
					tracked.LocalInode = loc.Inode
				}
				continue
			}
			// Pre-check remote version to prevent racing with another machine's upload.
			meta, err := client.GetFileMeta(ctx, tracked.ID)
			if err != nil {
				return report, err
			}
			if !meta.Trashed && meta.Version != 0 && meta.Version != tracked.RemoteVersion && !strings.EqualFold(meta.MD5Checksum, tracked.RemoteMD5) {
				report.Conflicts++
				conflictFull := conflictPath(loc.FullPath, opts.Hostname, opts.Now())
				recordAction(&report, opts, "conflict", rel)
				if !opts.DryRun {
					if err := os.Rename(loc.FullPath, conflictFull); err != nil {
						return report, err
					}
					conflictRel := relPathWithNewBase(rel, filepath.Base(conflictFull))
					if err := uploadNewLocalFile(ctx, client, pair, state, conflictRel, conflictFull, opts); err != nil {
						return report, err
					}
					if err := downloadAndRecord(ctx, client, pair, state, meta, rel, opts); err != nil {
						return report, err
					}
					mutations++
				}
				continue
			}

			report.Uploaded++
			recordAction(&report, opts, "update", rel)
			if !opts.DryRun {
				pendingUploads = append(pendingUploads, driveUploadJob{
					rel:       rel,
					full:      loc.FullPath,
					trackedID: tracked.ID,
				})
			}
			continue
		}

		// Untracked local file (skip if it was already handled as a rename target).
		if movedTo, ok := renamedInodes[loc.Inode]; ok && movedTo == rel {
			continue
		}
		report.Uploaded++
		recordAction(&report, opts, "upload", rel)
		if !opts.DryRun {
			parentID, err := ensureRemoteDir(ctx, client, state, parentOfRel(rel), opts.Now())
			if err != nil {
				return report, err
			}
			pendingUploads = append(pendingUploads, driveUploadJob{
				rel:      rel,
				full:     loc.FullPath,
				parentID: parentID,
			})
		}
	}

	if len(pendingUploads) > 0 && !opts.DryRun && !shouldStop(ctx, opts) {
		if err := runUploadPool(ctx, client, pair, state, pendingUploads, &mutations, opts); err != nil {
			return report, err
		}
	}

	if !opts.DryRun && !shouldStop(ctx, opts) {
		state.ChangeToken = newToken
		if err := SaveDriveState(pair.ID, state); err != nil {
			return report, err
		}
	}
	return report, nil
}

func isEchoChange(state *DriveState, ch DriveChange) bool {
	if ch.Removed || ch.File == nil || ch.File.Trashed {
		_, existed := state.Items[ch.FileID]
		return !existed
	}
	existing := state.Items[ch.FileID]
	if existing == nil {
		return false
	}
	rf := ch.File
	if existing.IsDir != rf.IsDir() || existing.Name != rf.Name || existing.ParentID != firstParent(rf.Parents) {
		return false
	}
	if rf.IsDir() {
		return true
	}
	sameVer := existing.RemoteVersion != 0 && rf.Version == existing.RemoteVersion
	sameMD5 := existing.RemoteMD5 != "" && strings.EqualFold(rf.MD5Checksum, existing.RemoteMD5)
	return sameVer || sameMD5
}

func resolveRemoteTree(rootID string, files []DriveFile, pair Pair) (map[string]DriveFile, map[string]DriveFile) {
	byID := make(map[string]DriveFile, len(files))
	for _, f := range files {
		if !f.Trashed {
			byID[f.ID] = f
		}
	}

	// Resolve folder paths first.
	folderRel := map[string]string{rootID: ""}
	var resolveDir func(id string, depth int) (string, bool)
	resolveDir = func(id string, depth int) (string, bool) {
		if rel, ok := folderRel[id]; ok {
			return rel, true
		}
		if depth > 64 {
			return "", false
		}
		f, ok := byID[id]
		if !ok || !f.IsDir() || len(f.Parents) == 0 {
			return "", false
		}
		pRel, ok := resolveDir(f.Parents[0], depth+1)
		if !ok {
			return "", false
		}
		rel := joinRel(pRel, f.Name)
		folderRel[id] = rel
		return rel, true
	}

	// Group by parent+name to deterministically disambiguate Drive duplicate filenames.
	dirs := map[string]DriveFile{}
	nonDirs := make([]DriveFile, 0, len(files))
	for _, f := range files {
		if f.Trashed || len(f.Parents) == 0 {
			continue
		}
		if f.IsDir() {
			if rel, ok := resolveDir(f.ID, 0); ok && rel != "" && !excludedPath(pair, rel) && !driveIgnored(rel) {
				dirs[rel] = f
			}
		} else {
			nonDirs = append(nonDirs, f)
		}
	}

	// Newest modifiedTime wins the clean filename; duplicates get a deterministic suffix.
	sort.Slice(nonDirs, func(i, j int) bool {
		ti, tj := nonDirs[i].ModTime(), nonDirs[j].ModTime()
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		return nonDirs[i].ID < nonDirs[j].ID
	})

	fileByPath := map[string]DriveFile{}
	for _, f := range nonDirs {
		pRel, ok := resolveDir(f.Parents[0], 0)
		if !ok {
			continue
		}
		rel := joinRel(pRel, f.Name)
		if excludedPath(pair, rel) || driveIgnored(rel) {
			continue
		}
		if _, collision := fileByPath[rel]; collision {
			shortID := f.ID
			if len(shortID) > 6 {
				shortID = shortID[:6]
			}
			rel = suffixPath(rel, " (dup "+shortID+")")
		}
		fileByPath[rel] = f
	}
	return fileByPath, dirs
}

func scanLocalTree(pair Pair) (map[string]localEntry, map[uint64]localEntry, error) {
	byPath := map[string]localEntry{}
	byInode := map[uint64]localEntry{}

	walkRoot := func(root, prefix string, skipRelocated bool) error {
		if _, err := os.Stat(root); os.IsNotExist(err) {
			return nil
		}
		return filepath.WalkDir(root, func(full string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if full == root {
				return nil
			}
			relFromRoot, err := filepath.Rel(root, full)
			if err != nil {
				return nil
			}
			rel := filepath.ToSlash(relFromRoot)
			if prefix != "" {
				rel = prefix + "/" + rel
			}
			if d.IsDir() {
				if skipRelocated && !strings.Contains(rel, "/") && skippedRoot(pair, d.Name()) {
					return filepath.SkipDir
				}
				if excludedPath(pair, rel) || driveIgnored(rel) {
					return filepath.SkipDir
				}
				byPath[rel] = localEntry{RelPath: rel, FullPath: full, IsDir: true}
				return nil
			}
			if excludedPath(pair, rel) || driveIgnored(rel) {
				return nil
			}
			if d.Type()&os.ModeSymlink != 0 {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return nil
			}
			ino := fileInode(info)
			entry := localEntry{
				RelPath:  rel,
				FullPath: full,
				IsDir:    false,
				Size:     info.Size(),
				ModTime:  info.ModTime().UnixNano(),
				Inode:    ino,
			}
			byPath[rel] = entry
			if ino != 0 {
				byInode[ino] = entry
			}
			return nil
		})
	}

	if err := walkRoot(pair.Local, "", true); err != nil {
		return nil, nil, err
	}
	for _, folder := range relocatedFolders(pair) {
		if excluded(pair, folder) {
			continue
		}
		byPath[folder] = localEntry{RelPath: folder, FullPath: FolderLocal(pair, folder), IsDir: true}
		if err := walkRoot(FolderLocal(pair, folder), folder, false); err != nil {
			return nil, nil, err
		}
	}
	return byPath, byInode, nil
}

func isLocalDirty(loc localEntry, item *DriveItem) (bool, error) {
	if loc.Size == item.LocalSize && loc.ModTime == item.LocalModTime {
		return false, nil
	}
	if item.RemoteMD5 == "" {
		return true, nil
	}
	md5sum, err := fileMD5(loc.FullPath)
	if err != nil {
		return false, err
	}
	return !strings.EqualFold(md5sum, item.RemoteMD5), nil
}

type driveDownloadJob struct {
	rf  DriveFile
	rel string
}

type driveUploadJob struct {
	rel       string
	full      string
	parentID  string
	trackedID string // non-empty when updating an existing Drive file
}

type transferTracker struct {
	mu        sync.Mutex
	active    map[string]map[string]any
	cb        func([]map[string]any)
	lastEmit  time.Time
	minPeriod time.Duration
}

func newTransferTracker(cb func([]map[string]any)) *transferTracker {
	return &transferTracker{
		active:    map[string]map[string]any{},
		cb:        cb,
		minPeriod: 150 * time.Millisecond,
	}
}

func (t *transferTracker) reporter(pair Pair, rel, full, direction string) ProgressFunc {
	if t == nil || t.cb == nil {
		return nil
	}
	dirCode := "up"
	if direction == "downloading" {
		dirCode = "down"
	}
	return func(done, total int64) {
		pct := 0
		if total > 0 {
			pct = int((done * 100) / total)
			if pct > 100 {
				pct = 100
			}
		}
		t.mu.Lock()
		t.active[rel] = map[string]any{
			"name":      filepath.Base(rel),
			"path":      full,
			"rel":       rel,
			"pair":      pair.ID,
			"provider":  firstNonEmpty(pair.Provider, "Google Drive"),
			"account":   firstNonEmpty(pair.Name, pair.ID),
			"action":    "syncing",
			"direction": dirCode,
			"detail":    fmt.Sprintf("%s %d%%", direction, pct),
			"percent":   pct,
			"done":      done,
			"total":     total,
		}
		now := time.Now()
		shouldEmit := now.Sub(t.lastEmit) >= t.minPeriod || done == 0 || (total > 0 && done >= total)
		var snap []map[string]any
		if shouldEmit {
			t.lastEmit = now
			snap = t.snapshotLocked()
		}
		t.mu.Unlock()
		if shouldEmit {
			t.cb(snap)
		}
	}
}

func (t *transferTracker) finish(rel string) {
	if t == nil || t.cb == nil {
		return
	}
	t.mu.Lock()
	delete(t.active, rel)
	snap := t.snapshotLocked()
	t.lastEmit = time.Now()
	t.mu.Unlock()
	t.cb(snap)
}

func (t *transferTracker) snapshotLocked() []map[string]any {
	if len(t.active) == 0 {
		return nil
	}
	keys := make([]string, 0, len(t.active))
	for k := range t.active {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]map[string]any, 0, len(keys))
	for _, k := range keys {
		out = append(out, t.active[k])
	}
	return out
}

func downloadToLocal(
	ctx context.Context,
	client DriveClient,
	pair Pair,
	rf DriveFile,
	rel string,
	now func() time.Time,
	onProgress ProgressFunc,
) (*DriveItem, error) {
	full := localPathForRel(pair, rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return nil, err
	}
	tmp := filepath.Join(filepath.Dir(full), ".cloudsync-tmp-"+rf.ID)
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return nil, err
	}
	dlErr := client.DownloadFile(ctx, rf.ID, f, onProgress)
	closeErr := f.Close()
	if dlErr != nil {
		_ = os.Remove(tmp)
		return nil, dlErr
	}
	if closeErr != nil {
		_ = os.Remove(tmp)
		return nil, closeErr
	}
	if rf.MD5Checksum != "" {
		got, err := fileMD5(tmp)
		if err != nil || !strings.EqualFold(got, rf.MD5Checksum) {
			_ = os.Remove(tmp)
			return nil, fmt.Errorf("download md5 mismatch for %s", rel)
		}
	}
	if mt := rf.ModTime(); !mt.IsZero() {
		_ = os.Chtimes(tmp, mt, mt)
	}
	if err := os.Rename(tmp, full); err != nil {
		_ = os.Remove(tmp)
		return nil, err
	}
	info, err := os.Stat(full)
	if err != nil {
		return nil, err
	}
	return driveItemFromRemote(rf, rel, info.Size(), info.ModTime().UnixNano(), fileInode(info), now()), nil
}

func runDownloadPool(
	ctx context.Context,
	client DriveClient,
	pair Pair,
	state *DriveState,
	jobs []driveDownloadJob,
	mutations *int,
	opts DriveSyncOptions,
) error {
	workers := opts.Concurrency
	if workers <= 0 {
		workers = defaultDriveConcurrency
	}
	if workers > len(jobs) {
		workers = len(jobs)
	}
	poolCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	tracker := newTransferTracker(opts.OnActivity)
	jobCh := make(chan driveDownloadJob, len(jobs))
	for _, j := range jobs {
		jobCh <- j
	}
	close(jobCh)

	var (
		wg       sync.WaitGroup
		stateMu  sync.Mutex
		firstErr error
	)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for job := range jobCh {
				if shouldStop(poolCtx, opts) {
					return
				}
				full := localPathForRel(pair, job.rel)
				item, err := downloadToLocal(poolCtx, client, pair, job.rf, job.rel, opts.Now, tracker.reporter(pair, job.rel, full, "downloading"))
				tracker.finish(job.rel)
				if err != nil {
					if isDriveAbuseError(err) {
						stateMu.Lock()
						rememberDriveAbuse(pair, job.rel)
						stateMu.Unlock()
						continue
					}
					stateMu.Lock()
					if firstErr == nil {
						firstErr = err
						cancel()
					}
					stateMu.Unlock()
					return
				}
				stateMu.Lock()
				state.Items[item.ID] = item
				*mutations++
				if *mutations%checkpointInterval == 0 {
					_ = SaveDriveState(pair.ID, state)
				}
				stateMu.Unlock()
				appendRecent(filepath.Base(job.rel), firstNonEmpty(pair.Provider, "Google Drive"))
			}
		}()
	}
	wg.Wait()
	if opts.OnActivity != nil {
		opts.OnActivity(nil)
	}
	return firstErr
}

func runUploadPool(
	ctx context.Context,
	client DriveClient,
	pair Pair,
	state *DriveState,
	jobs []driveUploadJob,
	mutations *int,
	opts DriveSyncOptions,
) error {
	workers := opts.Concurrency
	if workers <= 0 {
		workers = defaultDriveConcurrency
	}
	if workers > len(jobs) {
		workers = len(jobs)
	}
	poolCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	tracker := newTransferTracker(opts.OnActivity)
	jobCh := make(chan driveUploadJob, len(jobs))
	for _, j := range jobs {
		jobCh <- j
	}
	close(jobCh)

	var (
		wg       sync.WaitGroup
		stateMu  sync.Mutex
		firstErr error
	)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for job := range jobCh {
				if shouldStop(poolCtx, opts) {
					return
				}
				info, err := os.Stat(job.full)
				if err != nil {
					stateMu.Lock()
					if firstErr == nil {
						firstErr = err
						cancel()
					}
					stateMu.Unlock()
					return
				}
				f, err := os.Open(job.full)
				if err != nil {
					stateMu.Lock()
					if firstErr == nil {
						firstErr = err
						cancel()
					}
					stateMu.Unlock()
					return
				}
				onProgress := tracker.reporter(pair, job.rel, job.full, "uploading")
				var rf DriveFile
				if job.trackedID != "" {
					rf, err = client.UpdateFileContent(poolCtx, job.trackedID, f, info.Size(), info.ModTime(), onProgress)
				} else {
					rf, err = client.UploadNewFile(poolCtx, filepath.Base(job.rel), job.parentID, f, info.Size(), info.ModTime(), onProgress)
				}
				_ = f.Close()
				tracker.finish(job.rel)
				if err != nil {
					stateMu.Lock()
					if firstErr == nil {
						firstErr = err
						cancel()
					}
					stateMu.Unlock()
					return
				}
				item := driveItemFromRemote(rf, job.rel, info.Size(), info.ModTime().UnixNano(), fileInode(info), opts.Now())
				stateMu.Lock()
				state.Items[item.ID] = item
				*mutations++
				if *mutations%checkpointInterval == 0 {
					_ = SaveDriveState(pair.ID, state)
				}
				stateMu.Unlock()
				appendRecent(filepath.Base(job.rel), firstNonEmpty(pair.Provider, "Google Drive"))
			}
		}()
	}
	wg.Wait()
	if opts.OnActivity != nil {
		opts.OnActivity(nil)
	}
	return firstErr
}

func downloadAndRecord(
	ctx context.Context,
	client DriveClient,
	pair Pair,
	state *DriveState,
	rf DriveFile,
	rel string,
	opts DriveSyncOptions,
) error {
	full := localPathForRel(pair, rel)
	item, err := downloadToLocal(ctx, client, pair, rf, rel, opts.Now, makeProgressReporter(pair, rel, full, "downloading", opts.OnActivity))
	if err != nil {
		if isDriveAbuseError(err) {
			rememberDriveAbuse(pair, rel)
			return nil
		}
		return err
	}
	state.Items[item.ID] = item
	appendRecent(filepath.Base(rel), firstNonEmpty(pair.Provider, "Google Drive"))
	if opts.OnActivity != nil {
		opts.OnActivity(nil)
	}
	return nil
}

func uploadNewLocalFile(
	ctx context.Context,
	client DriveClient,
	pair Pair,
	state *DriveState,
	rel string,
	full string,
	opts DriveSyncOptions,
) error {
	parentID, err := ensureRemoteDir(ctx, client, state, parentOfRel(rel), opts.Now())
	if err != nil {
		return err
	}
	info, err := os.Stat(full)
	if err != nil {
		return err
	}
	f, err := os.Open(full)
	if err != nil {
		return err
	}
	defer f.Close()
	onProgress := makeProgressReporter(pair, rel, full, "uploading", opts.OnActivity)
	created, err := client.UploadNewFile(ctx, filepath.Base(rel), parentID, f, info.Size(), info.ModTime(), onProgress)
	if err != nil {
		return err
	}
	state.Items[created.ID] = driveItemFromRemote(created, rel, info.Size(), info.ModTime().UnixNano(), fileInode(info), opts.Now())
	appendRecent(filepath.Base(rel), firstNonEmpty(pair.Provider, "Google Drive"))
	if opts.OnActivity != nil {
		opts.OnActivity(nil)
	}
	return nil
}

func updateExistingLocalFile(
	ctx context.Context,
	client DriveClient,
	pair Pair,
	state *DriveState,
	tracked *DriveItem,
	loc localEntry,
	opts DriveSyncOptions,
) error {
	info, err := os.Stat(loc.FullPath)
	if err != nil {
		return err
	}
	f, err := os.Open(loc.FullPath)
	if err != nil {
		return err
	}
	defer f.Close()
	onProgress := makeProgressReporter(pair, tracked.RelPath, loc.FullPath, "uploading", opts.OnActivity)
	updated, err := client.UpdateFileContent(ctx, tracked.ID, f, info.Size(), info.ModTime(), onProgress)
	if err != nil {
		return err
	}
	state.Items[updated.ID] = driveItemFromRemote(updated, tracked.RelPath, info.Size(), info.ModTime().UnixNano(), fileInode(info), opts.Now())
	appendRecent(filepath.Base(tracked.RelPath), firstNonEmpty(pair.Provider, "Google Drive"))
	if opts.OnActivity != nil {
		opts.OnActivity(nil)
	}
	return nil
}

func ensureRemoteDir(ctx context.Context, client DriveClient, state *DriveState, rel string, now time.Time) (string, error) {
	rel = strings.Trim(rel, "/")
	if rel == "" {
		return state.RootID, nil
	}
	dirIDs := state.DirIDByRelPath()
	if id, ok := dirIDs[rel]; ok && id != "" {
		return id, nil
	}
	parts := strings.Split(rel, "/")
	parentID := state.RootID
	curRel := ""
	for _, part := range parts {
		curRel = joinRel(curRel, part)
		if id, ok := dirIDs[curRel]; ok && id != "" {
			parentID = id
			continue
		}
		created, err := client.CreateFolder(ctx, part, parentID)
		if err != nil {
			return "", err
		}
		state.Items[created.ID] = driveItemFromRemote(created, curRel, 0, 0, 0, now)
		dirIDs[curRel] = created.ID
		parentID = created.ID
	}
	return parentID, nil
}

func writeGoogleDocShortcut(pair Pair, rel string, rf DriveFile) error {
	ext := mimeExt[rf.MimeType]
	if ext == "" {
		return nil
	}
	target := localPathForRel(pair, rel)
	if !shortcutExts[strings.ToLower(filepath.Ext(target))] {
		target += ext
	}
	gdsheet := strings.TrimSuffix(target, filepath.Ext(target)) + ".gdsheet"
	if _, err := os.Stat(gdsheet); err == nil {
		return nil
	}
	payload := shortcutPayload(rf.ID, pair.Email)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	current, _ := os.ReadFile(target)
	if string(current) == payload {
		return nil
	}
	return os.WriteFile(target, []byte(payload), 0o644)
}

func makeProgressReporter(pair Pair, rel, full, direction string, cb func([]map[string]any)) ProgressFunc {
	if cb == nil {
		return nil
	}
	dirCode := "up"
	if direction == "downloading" {
		dirCode = "down"
	}
	return func(done, total int64) {
		pct := 0
		if total > 0 {
			pct = int((done * 100) / total)
			if pct > 100 {
				pct = 100
			}
		}
		cb([]map[string]any{{
			"name":      filepath.Base(rel),
			"path":      full,
			"rel":       rel,
			"pair":      pair.ID,
			"provider":  firstNonEmpty(pair.Provider, "Google Drive"),
			"account":   firstNonEmpty(pair.Name, pair.ID),
			"action":    "syncing",
			"direction": dirCode,
			"detail":    fmt.Sprintf("%s %d%%", direction, pct),
			"percent":   pct,
			"done":      done,
			"total":     total,
		}})
	}
}

func driveItemFromRemote(rf DriveFile, rel string, localSize, localModTime int64, inode uint64, now time.Time) *DriveItem {
	return &DriveItem{
		ID:            rf.ID,
		ParentID:      firstParent(rf.Parents),
		Name:          rf.Name,
		RelPath:       rel,
		IsDir:         rf.IsDir(),
		MimeType:      rf.MimeType,
		RemoteVersion: rf.Version,
		HeadRevID:     rf.HeadRevisionID,
		RemoteMD5:     rf.MD5Checksum,
		RemoteSize:    rf.Size,
		RemoteModTime: rf.ModTime().UnixNano(),
		LocalSize:     localSize,
		LocalModTime:  localModTime,
		LocalInode:    inode,
		SyncedAt:      now.Unix(),
	}
}

func conflictPath(full, hostname string, now time.Time) string {
	dir := filepath.Dir(full)
	base := filepath.Base(full)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	stamp := now.UTC().Format("2006-01-02")
	tag := fmt.Sprintf(" (conflict %s %s)", hostname, stamp)
	cand := filepath.Join(dir, stem+tag+ext)
	if _, err := os.Stat(cand); os.IsNotExist(err) {
		return cand
	}
	for i := 2; i < 100; i++ {
		cand = filepath.Join(dir, fmt.Sprintf("%s%s-%d%s", stem, tag, i, ext))
		if _, err := os.Stat(cand); os.IsNotExist(err) {
			return cand
		}
	}
	return filepath.Join(dir, fmt.Sprintf("%s%s-%d%s", stem, tag, now.Unix(), ext))
}

func suffixPath(rel, suffix string) string {
	dir := parentOfRel(rel)
	base := filepath.Base(rel)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	return joinRel(dir, stem+suffix+ext)
}

func relPathWithNewBase(rel, newBase string) string {
	return joinRel(parentOfRel(rel), newBase)
}

func updateChildPaths(state *DriveState, oldPrefix, newPrefix string) {
	prefix := oldPrefix + "/"
	for _, it := range state.Items {
		if strings.HasPrefix(it.RelPath, prefix) {
			it.RelPath = newPrefix + "/" + strings.TrimPrefix(it.RelPath, prefix)
		}
	}
}

func joinRel(parent, name string) string {
	parent = strings.Trim(parent, "/")
	name = strings.Trim(name, "/")
	if parent == "" {
		return name
	}
	return parent + "/" + name
}

func parentOfRel(rel string) string {
	rel = strings.Trim(rel, "/")
	if idx := strings.LastIndex(rel, "/"); idx >= 0 {
		return rel[:idx]
	}
	return ""
}

func firstParent(parents []string) string {
	if len(parents) == 0 {
		return ""
	}
	return parents[0]
}

func nonEmptySlice(s string) []string {
	if s == "" {
		return nil
	}
	return []string{s}
}

func shouldStop(ctx context.Context, opts DriveSyncOptions) bool {
	if ctx.Err() != nil {
		return true
	}
	return opts.CheckStop != nil && opts.CheckStop()
}

func recordAction(report *DriveSyncReport, opts DriveSyncOptions, action, rel string) {
	if len(report.Actions) < 200 {
		report.Actions = append(report.Actions, action+": "+rel)
	}
	if opts.OnEvent != nil {
		opts.OnEvent(action, rel)
	}
}

// Unused io import guard helper if needed
var _ = io.EOF
