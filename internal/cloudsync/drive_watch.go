package cloudsync

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
)

const watchDebounce = 1500 * time.Millisecond

// driveWatcher recursively watches local roots of Drive-engine pairs via Linux inotify.
// When a non-ignored local change settles (debounced), it signals WakeCh so the daemon
// uploads the change within ~2 seconds without polling spinning HDDs when idle.
type driveWatcher struct {
	watcher *fsnotify.Watcher
	wakeCh  chan struct{}
	doneCh  chan struct{}

	mu         sync.Mutex
	pairs      map[string]Pair
	dirToPair  map[string]string
	dirty      map[string]bool
	suppress   map[string]time.Time
	debounce   *time.Timer
	closed     bool
}

func newDriveWatcher() (*driveWatcher, error) {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	dw := &driveWatcher{
		watcher:   w,
		wakeCh:    make(chan struct{}, 1),
		doneCh:    make(chan struct{}),
		pairs:     map[string]Pair{},
		dirToPair: map[string]string{},
		dirty:     map[string]bool{},
		suppress:  map[string]time.Time{},
	}
	go dw.run()
	return dw, nil
}

func (dw *driveWatcher) WakeCh() <-chan struct{} {
	return dw.wakeCh
}

func (dw *driveWatcher) Close() {
	dw.mu.Lock()
	if dw.closed {
		dw.mu.Unlock()
		return
	}
	dw.closed = true
	if dw.debounce != nil {
		dw.debounce.Stop()
	}
	dw.mu.Unlock()
	_ = dw.watcher.Close()
	<-dw.doneCh
}

// Suppress pauses dirty marking for a pair while CloudSync itself is writing local files
// (plus a short grace period afterward for kernel event delivery).
func (dw *driveWatcher) Suppress(pairID string, until time.Time) {
	dw.mu.Lock()
	dw.suppress[pairID] = until
	dw.mu.Unlock()
}

// TakeDirty returns and clears the set of Drive pair IDs with pending local changes.
func (dw *driveWatcher) TakeDirty() map[string]bool {
	dw.mu.Lock()
	defer dw.mu.Unlock()
	if len(dw.dirty) == 0 {
		return nil
	}
	out := make(map[string]bool, len(dw.dirty))
	for id := range dw.dirty {
		out[id] = true
	}
	dw.dirty = map[string]bool{}
	return out
}

// SyncPairs ensures all active Drive-engine pairs (and their subdirectories) are watched.
func (dw *driveWatcher) SyncPairs(pairs []Pair) {
	active := map[string]Pair{}
	for _, p := range pairs {
		if p.Engine == "drive" && p.Local != "" {
			if st, err := os.Stat(p.Local); err == nil && st.IsDir() {
				active[p.ID] = p
			}
		}
	}

	dw.mu.Lock()
	dw.pairs = active
	dw.mu.Unlock()

	for _, p := range active {
		dw.watchTree(p, p.Local, "", true)
		for _, folder := range relocatedFolders(p) {
			if excluded(p, folder) {
				continue
			}
			dw.watchTree(p, FolderLocal(p, folder), folder, false)
		}
	}
}

func (dw *driveWatcher) watchTree(pair Pair, root, prefix string, skipRelocated bool) {
	if _, err := os.Stat(root); err != nil {
		return
	}
	_ = filepath.WalkDir(root, func(full string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return nil
		}
		if full != root {
			relFromRoot, relErr := filepath.Rel(root, full)
			if relErr != nil {
				return nil
			}
			rel := filepath.ToSlash(relFromRoot)
			if prefix != "" {
				rel = prefix + "/" + rel
			}
			if skipRelocated && !strings.Contains(rel, "/") && skippedRoot(pair, d.Name()) {
				return filepath.SkipDir
			}
			if excludedPath(pair, rel) || driveIgnored(rel) {
				return filepath.SkipDir
			}
		}
		dw.addDir(full, pair.ID)
		return nil
	})
}

func (dw *driveWatcher) addDir(dir, pairID string) {
	dw.mu.Lock()
	if dw.closed {
		dw.mu.Unlock()
		return
	}
	if _, exists := dw.dirToPair[dir]; exists {
		dw.mu.Unlock()
		return
	}
	dw.dirToPair[dir] = pairID
	dw.mu.Unlock()

	if err := dw.watcher.Add(dir); err != nil {
		dw.mu.Lock()
		delete(dw.dirToPair, dir)
		dw.mu.Unlock()
	}
}

func (dw *driveWatcher) pairForPath(path string) (Pair, string, bool) {
	dw.mu.Lock()
	defer dw.mu.Unlock()
	if id, ok := dw.dirToPair[filepath.Dir(path)]; ok {
		if p, ok2 := dw.pairs[id]; ok2 {
			return p, id, true
		}
	}
	if id, ok := dw.dirToPair[path]; ok {
		if p, ok2 := dw.pairs[id]; ok2 {
			return p, id, true
		}
	}
	return Pair{}, "", false
}

func (dw *driveWatcher) relForPath(pair Pair, full string) (string, bool) {
	for _, folder := range relocatedFolders(pair) {
		base := FolderLocal(pair, folder)
		if full == base {
			return folder, true
		}
		if strings.HasPrefix(full, base+string(filepath.Separator)) {
			rel, err := filepath.Rel(base, full)
			if err == nil {
				return folder + "/" + filepath.ToSlash(rel), true
			}
		}
	}
	if full == pair.Local {
		return "", true
	}
	if strings.HasPrefix(full, pair.Local+string(filepath.Separator)) {
		rel, err := filepath.Rel(pair.Local, full)
		if err == nil {
			return filepath.ToSlash(rel), true
		}
	}
	return "", false
}

func (dw *driveWatcher) run() {
	defer close(dw.doneCh)
	for {
		select {
		case ev, ok := <-dw.watcher.Events:
			if !ok {
				return
			}
			// Ignore pure chmod/metadata noise.
			if ev.Op == fsnotify.Chmod {
				continue
			}
			pair, pairID, ok := dw.pairForPath(ev.Name)
			if !ok {
				continue
			}
			rel, ok := dw.relForPath(pair, ev.Name)
			if !ok || rel == "" || excludedPath(pair, rel) || driveIgnored(rel) {
				continue
			}
			// If a new directory was created, watch it recursively right away.
			if ev.Op&fsnotify.Create != 0 {
				if st, err := os.Stat(ev.Name); err == nil && st.IsDir() {
					dw.watchTree(pair, ev.Name, rel, false)
				}
			}
			dw.markDirty(pairID)
		case _, ok := <-dw.watcher.Errors:
			if !ok {
				return
			}
		}
	}
}

func (dw *driveWatcher) markDirty(pairID string) {
	dw.mu.Lock()
	defer dw.mu.Unlock()
	if dw.closed {
		return
	}
	if until, ok := dw.suppress[pairID]; ok && time.Now().Before(until) {
		return
	}
	dw.dirty[pairID] = true
	if dw.debounce != nil {
		dw.debounce.Stop()
	}
	dw.debounce = time.AfterFunc(watchDebounce, func() {
		select {
		case dw.wakeCh <- struct{}{}:
		default:
		}
	})
}
