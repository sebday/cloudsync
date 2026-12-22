package cloudsync

import (
	"crypto/md5"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	_ "modernc.org/sqlite"
)

type DriveItem struct {
	ID            string `json:"id"`
	ParentID      string `json:"parentId"`
	Name          string `json:"name"`
	RelPath       string `json:"relPath"`
	IsDir         bool   `json:"isDir,omitempty"`
	MimeType      string `json:"mimeType,omitempty"`
	RemoteVersion int64  `json:"remoteVersion"`
	HeadRevID     string `json:"headRevId,omitempty"`
	RemoteMD5     string `json:"remoteMd5,omitempty"`
	RemoteSize    int64  `json:"remoteSize"`
	RemoteModTime int64  `json:"remoteModTime"`
	LocalSize     int64  `json:"localSize"`
	LocalModTime  int64  `json:"localModTime"`
	LocalInode    uint64 `json:"localInode,omitempty"`
	SyncedAt      int64  `json:"syncedAt"`
}

type DriveState struct {
	Version     int                   `json:"version"`
	RootID      string                `json:"rootId"`
	ChangeToken string                `json:"changeToken"`
	Items       map[string]*DriveItem `json:"items"`

	// Snapshot of what was last loaded from / saved to SQLite so SaveDriveState
	// only writes the delta (O(changes) instead of rewriting all rows).
	loaded map[string]DriveItem
}

const driveSchemaSQL = `
CREATE TABLE IF NOT EXISTS pairs (
	pair_id      TEXT PRIMARY KEY,
	root_id      TEXT NOT NULL DEFAULT '',
	change_token TEXT NOT NULL DEFAULT '',
	updated_at   INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS items (
	pair_id        TEXT NOT NULL,
	id             TEXT NOT NULL,
	parent_id      TEXT NOT NULL DEFAULT '',
	name           TEXT NOT NULL DEFAULT '',
	rel_path       TEXT NOT NULL DEFAULT '',
	is_dir         INTEGER NOT NULL DEFAULT 0,
	mime_type      TEXT NOT NULL DEFAULT '',
	remote_version INTEGER NOT NULL DEFAULT 0,
	head_rev_id    TEXT NOT NULL DEFAULT '',
	remote_md5     TEXT NOT NULL DEFAULT '',
	remote_size    INTEGER NOT NULL DEFAULT 0,
	remote_mod_ns  INTEGER NOT NULL DEFAULT 0,
	local_size     INTEGER NOT NULL DEFAULT 0,
	local_mod_ns   INTEGER NOT NULL DEFAULT 0,
	local_inode    INTEGER NOT NULL DEFAULT 0,
	synced_at      INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (pair_id, id)
);
CREATE INDEX IF NOT EXISTS idx_items_rel ON items(pair_id, rel_path);
CREATE INDEX IF NOT EXISTS idx_items_inode ON items(pair_id, local_inode) WHERE local_inode != 0;
CREATE INDEX IF NOT EXISTS idx_items_parent ON items(pair_id, parent_id);
CREATE TABLE IF NOT EXISTS events (
	id       INTEGER PRIMARY KEY AUTOINCREMENT,
	pair_id  TEXT NOT NULL,
	at       INTEGER NOT NULL,
	action   TEXT NOT NULL,
	rel_path TEXT NOT NULL,
	file_id  TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_events_pair_at ON events(pair_id, at DESC);
`

func DriveDBFile() string {
	return filepath.Join(StateDir(), "drive.db")
}

func legacyDriveStateFile(pairID string) string {
	return filepath.Join(StateDir(), "drive-state-"+pairID+".json")
}

func openDriveDB() (*sql.DB, error) {
	if err := os.MkdirAll(StateDir(), 0o700); err != nil {
		return nil, err
	}
	dsn := DriveDBFile() + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(driveSchemaSQL); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("init drive db schema: %w", err)
	}
	return db, nil
}

func LoadDriveState(pairID string) (*DriveState, error) {
	db, err := openDriveDB()
	if err != nil {
		return nil, err
	}
	defer db.Close()

	st := &DriveState{
		Version: 1,
		Items:   map[string]*DriveItem{},
		loaded:  map[string]DriveItem{},
	}

	err = db.QueryRow(
		`SELECT root_id, change_token FROM pairs WHERE pair_id = ?`,
		pairID,
	).Scan(&st.RootID, &st.ChangeToken)
	if err == sql.ErrNoRows {
		// One-time transparent migration from legacy JSON state if present.
		legacy := legacyDriveStateFile(pairID)
		var old DriveState
		if readErr := ReadJSON(legacy, &old); readErr == nil && (old.RootID != "" || len(old.Items) > 0) {
			if old.Items == nil {
				old.Items = map[string]*DriveItem{}
			}
			old.Version = 1
			old.loaded = nil
			if saveErr := saveDriveStateWithDB(db, pairID, &old); saveErr != nil {
				return nil, fmt.Errorf("migrate legacy drive state for %s: %w", pairID, saveErr)
			}
			_ = os.Remove(legacy)
			return &old, nil
		}
		return st, nil
	}
	if err != nil {
		return nil, err
	}

	rows, err := db.Query(`
		SELECT id, parent_id, name, rel_path, is_dir, mime_type,
		       remote_version, head_rev_id, remote_md5, remote_size, remote_mod_ns,
		       local_size, local_mod_ns, local_inode, synced_at
		FROM items WHERE pair_id = ?`, pairID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var it DriveItem
		var isDir int
		var inode int64
		if err := rows.Scan(
			&it.ID, &it.ParentID, &it.Name, &it.RelPath, &isDir, &it.MimeType,
			&it.RemoteVersion, &it.HeadRevID, &it.RemoteMD5, &it.RemoteSize, &it.RemoteModTime,
			&it.LocalSize, &it.LocalModTime, &inode, &it.SyncedAt,
		); err != nil {
			return nil, err
		}
		it.IsDir = isDir != 0
		if inode > 0 {
			it.LocalInode = uint64(inode)
		}
		cp := it
		st.Items[it.ID] = &cp
		st.loaded[it.ID] = it
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return st, nil
}

func SaveDriveState(pairID string, st *DriveState) error {
	db, err := openDriveDB()
	if err != nil {
		return err
	}
	defer db.Close()
	return saveDriveStateWithDB(db, pairID, st)
}

func saveDriveStateWithDB(db *sql.DB, pairID string, st *DriveState) error {
	if st.Version == 0 {
		st.Version = 1
	}
	if st.Items == nil {
		st.Items = map[string]*DriveItem{}
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.Exec(`
		INSERT INTO pairs (pair_id, root_id, change_token, updated_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(pair_id) DO UPDATE SET
			root_id = excluded.root_id,
			change_token = excluded.change_token,
			updated_at = excluded.updated_at`,
		pairID, st.RootID, st.ChangeToken, time.Now().Unix(),
	); err != nil {
		return err
	}

	upsertStmt, err := tx.Prepare(`
		INSERT INTO items (
			pair_id, id, parent_id, name, rel_path, is_dir, mime_type,
			remote_version, head_rev_id, remote_md5, remote_size, remote_mod_ns,
			local_size, local_mod_ns, local_inode, synced_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(pair_id, id) DO UPDATE SET
			parent_id = excluded.parent_id,
			name = excluded.name,
			rel_path = excluded.rel_path,
			is_dir = excluded.is_dir,
			mime_type = excluded.mime_type,
			remote_version = excluded.remote_version,
			head_rev_id = excluded.head_rev_id,
			remote_md5 = excluded.remote_md5,
			remote_size = excluded.remote_size,
			remote_mod_ns = excluded.remote_mod_ns,
			local_size = excluded.local_size,
			local_mod_ns = excluded.local_mod_ns,
			local_inode = excluded.local_inode,
			synced_at = excluded.synced_at`)
	if err != nil {
		return err
	}
	defer upsertStmt.Close()

	if st.loaded == nil {
		if _, err := tx.Exec(`DELETE FROM items WHERE pair_id = ?`, pairID); err != nil {
			return err
		}
		for _, it := range st.Items {
			if it == nil || it.ID == "" {
				continue
			}
			if err := execUpsertItem(upsertStmt, pairID, it); err != nil {
				return err
			}
		}
	} else {
		delStmt, err := tx.Prepare(`DELETE FROM items WHERE pair_id = ? AND id = ?`)
		if err != nil {
			return err
		}
		defer delStmt.Close()

		for id := range st.loaded {
			if _, still := st.Items[id]; !still {
				if _, err := delStmt.Exec(pairID, id); err != nil {
					return err
				}
			}
		}
		for id, it := range st.Items {
			if it == nil || it.ID == "" {
				continue
			}
			if prev, existed := st.loaded[id]; existed && prev == *it {
				continue
			}
			if err := execUpsertItem(upsertStmt, pairID, it); err != nil {
				return err
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return err
	}

	// Refresh in-memory snapshot to reflect committed DB state.
	snap := make(map[string]DriveItem, len(st.Items))
	for id, it := range st.Items {
		if it != nil && it.ID != "" {
			snap[id] = *it
		}
	}
	st.loaded = snap
	return nil
}

func execUpsertItem(stmt *sql.Stmt, pairID string, it *DriveItem) error {
	isDir := 0
	if it.IsDir {
		isDir = 1
	}
	_, err := stmt.Exec(
		pairID, it.ID, it.ParentID, it.Name, it.RelPath, isDir, it.MimeType,
		it.RemoteVersion, it.HeadRevID, it.RemoteMD5, it.RemoteSize, it.RemoteModTime,
		it.LocalSize, it.LocalModTime, int64(it.LocalInode), it.SyncedAt,
	)
	return err
}

func ResetDriveState(pairID string) error {
	_ = os.Remove(legacyDriveStateFile(pairID))
	if _, err := os.Stat(DriveDBFile()); os.IsNotExist(err) {
		return nil
	}
	db, err := openDriveDB()
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM items WHERE pair_id = ?`, pairID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM pairs WHERE pair_id = ?`, pairID); err != nil {
		return err
	}
	return tx.Commit()
}

func RecordDriveEvent(pairID, action, relPath, fileID string) {
	if pairID == "" || action == "" || action == "adopt" {
		return
	}
	db, err := openDriveDB()
	if err != nil {
		return
	}
	defer db.Close()
	_, _ = db.Exec(
		`INSERT INTO events (pair_id, at, action, rel_path, file_id) VALUES (?, ?, ?, ?, ?)`,
		pairID, time.Now().Unix(), action, relPath, fileID,
	)
	_, _ = db.Exec(`
		DELETE FROM events
		WHERE pair_id = ? AND id NOT IN (
			SELECT id FROM events WHERE pair_id = ? ORDER BY id DESC LIMIT 5000
		)`, pairID, pairID)
}

// DrivePairTotals returns the synced file count and total bytes for a Drive pair
// directly from SQLite in <1ms without walking the filesystem.
func DrivePairTotals(pairID string) (int, int64, bool) {
	if pairID == "" {
		return 0, 0, false
	}
	if _, err := os.Stat(DriveDBFile()); os.IsNotExist(err) {
		return 0, 0, false
	}
	db, err := openDriveDB()
	if err != nil {
		return 0, 0, false
	}
	defer db.Close()
	var hasPair int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pairs WHERE pair_id = ?`, pairID).Scan(&hasPair); err != nil || hasPair == 0 {
		return 0, 0, false
	}
	var count int
	var totalBytes int64
	if err := db.QueryRow(
		`SELECT COUNT(*), COALESCE(SUM(local_size), 0) FROM items WHERE pair_id = ? AND is_dir = 0`,
		pairID,
	).Scan(&count, &totalBytes); err != nil {
		return 0, 0, false
	}
	return count, totalBytes, true
}

func (s *DriveState) ByRelPath() map[string]*DriveItem {
	out := make(map[string]*DriveItem, len(s.Items))
	for _, it := range s.Items {
		if it.RelPath != "" {
			out[it.RelPath] = it
		}
	}
	return out
}

func (s *DriveState) ByInode() map[uint64]*DriveItem {
	out := make(map[uint64]*DriveItem, len(s.Items))
	for _, it := range s.Items {
		if !it.IsDir && it.LocalInode != 0 {
			out[it.LocalInode] = it
		}
	}
	return out
}

func (s *DriveState) DirIDByRelPath() map[string]string {
	out := map[string]string{"": s.RootID}
	for _, it := range s.Items {
		if it.IsDir && it.RelPath != "" {
			out[it.RelPath] = it.ID
		}
	}
	return out
}

func fileMD5(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := md5.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func fileInode(info os.FileInfo) uint64 {
	if info == nil {
		return 0
	}
	if sys, ok := info.Sys().(*syscall.Stat_t); ok {
		return sys.Ino
	}
	return 0
}

// driveIgnored reports whether a relative path (slash-separated) should be ignored by the Drive engine.
func driveIgnored(rel string) bool {
	rel = strings.Trim(strings.ReplaceAll(rel, "\\", "/"), "/")
	if rel == "" {
		return true
	}
	parts := strings.Split(rel, "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return true
		}
		if part == ".insync" || strings.HasPrefix(part, ".Trash-") || strings.HasPrefix(part, ".cloudsync-tmp-") {
			return true
		}
	}
	base := parts[len(parts)-1]
	if base == "RCLONE_TEST" || base == ".DS_Store" || strings.HasPrefix(base, ".~") || strings.HasPrefix(base, "~$") {
		return true
	}
	lower := strings.ToLower(base)
	for _, ext := range []string{
		".gdoc", ".gsheet", ".gslides", ".gdraw", ".gform",
		".gdsheet", ".gddoc", ".gdslides", ".gdlink", ".gdform", ".gmap", ".gsite",
		".insyncdl",
	} {
		if strings.HasSuffix(lower, ext) {
			return true
		}
	}
	return false
}

// localPathForRel maps a Drive-relative slash path to the actual local filesystem path,
// honouring relocated top-level folders (pair.FolderLocals).
func localPathForRel(pair Pair, rel string) string {
	return localDocPath(pair, rel)
}
