package cloudsync

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

func blockedSideKey(side SyncSide) string {
	if side.Folder == "" {
		return side.Pair.ID
	}
	return side.Pair.ID + "--" + side.Folder
}

func BlockedFilesFile(side SyncSide) string {
	return filepath.Join(StateDir(), "blocked-"+blockedSideKey(side)+".txt")
}

func RuntimeFiltersFile(side SyncSide) string {
	return filepath.Join(StateDir(), "bisync-filters-"+blockedSideKey(side)+".txt")
}

func baseSideFilters(side SyncSide) string {
	if side.Folder == "" {
		return FiltersFor(side.Pair)
	}
	return FiltersFile()
}

func isDriveAbuseMessage(msg string) bool {
	lower := strings.ToLower(msg)
	return strings.Contains(lower, "cannotdownloadabusivefile") ||
		strings.Contains(lower, "drive-acknowledge-abuse") ||
		strings.Contains(lower, "identified as malware or spam")
}

func isDriveAbuseError(err error) bool {
	return err != nil && isDriveAbuseMessage(err.Error())
}

func cleanBlockedPath(path string) string {
	path = strings.TrimSpace(strings.ReplaceAll(path, "\\", "/"))
	path = strings.Trim(path, "/")
	if path == "" || path == "." || strings.Contains(path, "\n") {
		return ""
	}
	for _, part := range strings.Split(path, "/") {
		if part == "" || part == "." || part == ".." {
			return ""
		}
	}
	base := filepath.Base(path)
	switch base {
	case "copy2to1", "copy1to2", "rclone", "RCLONE_TEST":
		return ""
	}
	return path
}

func abusivePathFromLine(line string) string {
	text := strings.TrimSpace(line)
	if text == "" {
		return ""
	}
	msg := text
	object := ""
	if strings.HasPrefix(text, "{") {
		var payload struct {
			Msg    string `json:"msg"`
			Object string `json:"object"`
		}
		if json.Unmarshal([]byte(text), &payload) == nil {
			msg = payload.Msg
			object = payload.Object
		}
	}
	if !isDriveAbuseMessage(msg) && !isDriveAbuseMessage(text) {
		return ""
	}
	return cleanBlockedPath(object)
}

func abusivePathsFromLog(text string) []string {
	seen := map[string]bool{}
	out := make([]string, 0)
	for _, line := range strings.Split(text, "\n") {
		path := abusivePathFromLine(line)
		if path == "" || seen[path] {
			continue
		}
		seen[path] = true
		out = append(out, path)
	}
	return out
}

func LoadBlockedFiles(side SyncSide) []string {
	raw, err := os.ReadFile(BlockedFilesFile(side))
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	out := make([]string, 0)
	for _, line := range strings.Split(string(raw), "\n") {
		path := cleanBlockedPath(line)
		if path == "" || seen[path] {
			continue
		}
		seen[path] = true
		out = append(out, path)
	}
	sort.Strings(out)
	return out
}

func blockedFile(pairID, rel string) bool {
	path := cleanBlockedPath(rel)
	if path == "" {
		return false
	}
	for _, item := range LoadBlockedFiles(SyncSide{Pair: Pair{ID: pairID}}) {
		if item == path {
			return true
		}
	}
	return false
}

func AddBlockedFile(side SyncSide, rel string) (bool, error) {
	path := cleanBlockedPath(rel)
	if path == "" {
		return false, fmt.Errorf("blocked path is empty")
	}
	current := LoadBlockedFiles(side)
	for _, item := range current {
		if item == path {
			return false, nil
		}
	}
	current = append(current, path)
	sort.Strings(current)
	if err := EnsureDir(StateDir()); err != nil {
		return false, err
	}
	text := strings.Join(current, "\n") + "\n"
	if err := os.WriteFile(BlockedFilesFile(side), []byte(text), 0o600); err != nil {
		return false, err
	}
	return true, os.Chmod(BlockedFilesFile(side), 0o600)
}

func rememberAbusiveFromLog(side SyncSide, logText string) int {
	added := 0
	for _, path := range abusivePathsFromLog(logText) {
		ok, err := AddBlockedFile(side, path)
		if err != nil || !ok {
			continue
		}
		added++
		logLine(fmt.Sprintf("%s: skipping %s because Google blocked it as malware or spam", blockedSideKey(side), path))
	}
	return added
}

func rememberDriveAbuse(pair Pair, rel string) {
	if _, err := AddBlockedFile(SyncSide{Pair: pair}, rel); err != nil {
		return
	}
	logLine(fmt.Sprintf("%s: skipping %s because Google blocked it as malware or spam", pair.ID, cleanBlockedPath(rel)))
}

func WriteRuntimeFilters(side SyncSide) (string, error) {
	base, err := os.ReadFile(baseSideFilters(side))
	if err != nil {
		base = []byte(DefaultFilters)
	}
	var b strings.Builder
	b.Write(base)
	if len(base) > 0 && base[len(base)-1] != '\n' {
		b.WriteByte('\n')
	}
	blocked := LoadBlockedFiles(side)
	if len(blocked) > 0 {
		b.WriteString("# Files Google blocked as malware or spam. CloudSync skips these and syncs the rest.\n")
		for _, path := range blocked {
			fmt.Fprintf(&b, "- /%s\n", escapeFilter(path))
		}
	}
	next := b.String()
	path := RuntimeFiltersFile(side)
	prev, _ := os.ReadFile(path)
	if string(prev) == next {
		return path, nil
	}
	if err := EnsureDir(StateDir()); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, []byte(next), 0o600); err != nil {
		return "", err
	}
	return path, os.Chmod(path, 0o600)
}

func runtimeFiltersNeedResync(side SyncSide) bool {
	path, err := WriteRuntimeFilters(side)
	if err != nil || path == "" {
		return false
	}
	_, err = os.Stat(path + ".md5")
	return os.IsNotExist(err)
}

func prepareSideResync(side SyncSide, force bool) bool {
	_, _ = WriteRuntimeFilters(side)
	return sideNeedsResync(side, force) || runtimeFiltersNeedResync(side)
}
