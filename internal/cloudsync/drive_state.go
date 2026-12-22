package cloudsync

import (
	"crypto/md5"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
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
}

func DriveStateFile(pairID string) string {
	return filepath.Join(StateDir(), "drive-state-"+pairID+".json")
}

func LoadDriveState(pairID string) (*DriveState, error) {
	var st DriveState
	err := ReadJSON(DriveStateFile(pairID), &st)
	if err != nil {
		if os.IsNotExist(err) {
			return &DriveState{Version: 1, Items: map[string]*DriveItem{}}, nil
		}
		return nil, err
	}
	if st.Items == nil {
		st.Items = map[string]*DriveItem{}
	}
	if st.Version == 0 {
		st.Version = 1
	}
	return &st, nil
}

func SaveDriveState(pairID string, st *DriveState) error {
	if st.Version == 0 {
		st.Version = 1
	}
	if st.Items == nil {
		st.Items = map[string]*DriveItem{}
	}
	return WriteJSON(DriveStateFile(pairID), st)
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
