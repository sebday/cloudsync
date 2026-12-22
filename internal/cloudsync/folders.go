package cloudsync

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type quotaCache struct {
	Accounts map[string]quotaEntry `json:"accounts"`
}

type quotaEntry struct {
	Used  int64 `json:"used"`
	Total int64 `json:"total"`
	Free  int64 `json:"free"`
	At    int64 `json:"at"`
}

func excluded(pair Pair, name string) bool {
	for _, item := range pair.Exclude {
		if item == name {
			return true
		}
	}
	return false
}

func excludedPath(pair Pair, rel string) bool {
	rel = strings.Trim(strings.ReplaceAll(rel, "\\", "/"), "/")
	if rel == "" {
		return false
	}
	root := rel
	if i := strings.Index(rel, "/"); i >= 0 {
		root = rel[:i]
	}
	return excluded(pair, root)
}

func validFolderName(name string) bool {
	name = strings.TrimSpace(name)
	return name != "" && !strings.Contains(name, "/") && name != "." && name != ".."
}

func DefaultFolderLocal(pair Pair, folder string) string {
	return filepath.Join(pair.Local, folder)
}

func FolderLocal(pair Pair, folder string) string {
	if pair.FolderLocals != nil {
		if path := strings.TrimSpace(pair.FolderLocals[folder]); path != "" {
			return path
		}
	}
	return DefaultFolderLocal(pair, folder)
}

func relocated(pair Pair, folder string) bool {
	return FolderLocal(pair, folder) != DefaultFolderLocal(pair, folder)
}

func skippedRoot(pair Pair, name string) bool {
	return excluded(pair, name) || relocated(pair, name)
}

func pairFilterNames(pair Pair) []string {
	names := append([]string{}, pair.Exclude...)
	for folder := range pair.FolderLocals {
		names = append(names, folder)
	}
	return cleanExclude(names)
}

func relocatedFolders(pair Pair) []string {
	names := make([]string, 0, len(pair.FolderLocals))
	for folder := range pair.FolderLocals {
		if relocated(pair, folder) {
			names = append(names, folder)
		}
	}
	sort.Strings(names)
	return names
}

func FolderRemoteSpec(pair Pair, folder string) string {
	base := strings.TrimSuffix(RemoteSpec(pair), ":")
	path := strings.Trim(pair.RemotePath, "/")
	if path != "" {
		return pair.Remote + ":" + path + "/" + folder
	}
	if strings.HasSuffix(RemoteSpec(pair), ":") {
		return pair.Remote + ":" + folder
	}
	return base + "/" + folder
}

func FolderSynced(pairID, folder string) bool {
	_, err := os.Stat(FolderSyncFile(pairID, folder))
	return err == nil
}

func MarkFolderSynced(pairID, folder string) error {
	if err := EnsureDir(StateDir()); err != nil {
		return err
	}
	return os.WriteFile(FolderSyncFile(pairID, folder), []byte(fmt.Sprintf("%d\n", Now())), 0o600)
}

func ClearFolderSynced(pairID, folder string) {
	_ = os.Remove(FolderSyncFile(pairID, folder))
}

func filtersDigest(pair Pair) (string, error) {
	side := SyncSide{Pair: pair, Local: pair.Local, Remote: RemoteSpec(pair)}
	path, err := WriteRuntimeFilters(side)
	if err != nil {
		path = FiltersFor(pair)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func FiltersChanged(pair Pair) bool {
	digest, err := filtersDigest(pair)
	if err != nil {
		return false
	}
	saved, err := os.ReadFile(PairFiltersHashFile(pair.ID))
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(saved)) != digest
}

func SaveFiltersHash(pair Pair) error {
	digest, err := filtersDigest(pair)
	if err != nil {
		return err
	}
	if err := EnsureDir(StateDir()); err != nil {
		return err
	}
	return os.WriteFile(PairFiltersHashFile(pair.ID), []byte(digest+"\n"), 0o600)
}

func escapeFilter(name string) string {
	replacer := strings.NewReplacer(
		`\`, `\\`,
		`*`, `\*`,
		`?`, `\?`,
		`[`, `\[`,
		`]`, `\]`,
		`{`, `\{`,
		`}`, `\}`,
	)
	return replacer.Replace(name)
}

func FiltersFor(pair Pair) string {
	if len(pairFilterNames(pair)) == 0 {
		return FiltersFile()
	}
	path := PairFiltersFile(pair.ID)
	_ = WritePairFilters(pair)
	return path
}

func WritePairFilters(pair Pair) error {
	base, err := os.ReadFile(FiltersFile())
	if err != nil {
		base = []byte(DefaultFilters)
	}
	var b strings.Builder
	b.Write(base)
	if len(base) > 0 && base[len(base)-1] != '\n' {
		b.WriteByte('\n')
	}
	names := pairFilterNames(pair)
	sort.Strings(names)
	for _, name := range names {
		escaped := escapeFilter(name)
		fmt.Fprintf(&b, "- /%s/**\n- /%s\n", escaped, escaped)
	}
	next := b.String()
	prev, _ := os.ReadFile(PairFiltersFile(pair.ID))
	if string(prev) == next {
		return nil
	}
	if err := EnsureDir(ConfigDir()); err != nil {
		return err
	}
	if err := os.WriteFile(PairFiltersFile(pair.ID), []byte(next), 0o600); err != nil {
		return err
	}
	return os.Chmod(PairFiltersFile(pair.ID), 0o600)
}

func SetFolderIncluded(pairID, folder string, included bool) error {
	folder = strings.TrimSpace(folder)
	if folder == "" || strings.Contains(folder, "/") || folder == "." || folder == ".." {
		return fmt.Errorf("invalid folder")
	}
	if bisyncRunning() {
		return fmt.Errorf("stop CloudSync sync before changing folder settings")
	}
	cfg, err := EnsureConfig()
	if err != nil {
		return err
	}
	pair := PairByID(cfg, pairID)
	if pair == nil {
		return fmt.Errorf("unknown pair: %s", pairID)
	}
	before := strings.Join(pair.Exclude, "\n")
	next := make([]string, 0, len(pair.Exclude)+1)
	for _, name := range pair.Exclude {
		if name != folder {
			next = append(next, name)
		}
	}
	if !included {
		next = append(next, folder)
	}
	pair.Exclude = cleanExclude(next)
	if strings.Join(pair.Exclude, "\n") == before {
		return nil
	}
	pair.NeedsResync = true
	if relocated(*pair, folder) {
		ClearFolderSynced(pair.ID, folder)
	}
	if pair.Engine == "drive" && included {
		// Re-including a previously excluded folder requires adopting/downloading it from Drive.
		_ = ResetDriveState(pair.ID)
	}
	if err := SaveConfig(cfg); err != nil {
		return err
	}
	if len(pairFilterNames(*pair)) > 0 {
		return WritePairFilters(*pair)
	}
	return nil
}

func cleanFolderPath(path string) (string, error) {
	path = strings.TrimSpace(expandHome(path))
	if path == "" || !filepath.IsAbs(path) {
		return "", fmt.Errorf("folder path must be absolute")
	}
	path = filepath.Clean(path)
	if path == "/" {
		return "", fmt.Errorf("invalid folder path")
	}
	return path, nil
}

func pathInside(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)))
}

func ensureFolderLocation(dest string) error {
	if st, err := os.Stat(dest); err == nil {
		if !st.IsDir() {
			return fmt.Errorf("%s is not a folder", dest)
		}
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	return os.MkdirAll(dest, 0o755)
}

func validateFolderLocation(cfg Config, pair Pair, folder, dest string) error {
	if dest == DefaultFolderLocal(pair, folder) {
		return nil
	}
	if dest == pair.Local || pathInside(dest, pair.Local) {
		return fmt.Errorf("folder path cannot replace the account folder")
	}
	if pathInside(pair.Local, dest) {
		return fmt.Errorf("%s must stay outside %s", folder, pair.Local)
	}
	for _, other := range cfg.Pairs {
		if other.Local == dest || pathInside(dest, other.Local) || pathInside(other.Local, dest) {
			return fmt.Errorf("%s overlaps %s", dest, other.Local)
		}
	}
	for name, path := range pair.FolderLocals {
		if name == folder {
			continue
		}
		if path == dest || pathInside(path, dest) || pathInside(dest, path) {
			return fmt.Errorf("%s overlaps %s", dest, path)
		}
	}
	if st, err := os.Stat(dest); err == nil {
		if !st.IsDir() {
			return fmt.Errorf("%s is not a folder", dest)
		}
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	parent := filepath.Dir(dest)
	if st, err := os.Stat(parent); err != nil || !st.IsDir() {
		return fmt.Errorf("%s is not available", parent)
	}
	return nil
}

func validateRootLocation(cfg Config, pair Pair, dest string) error {
	for _, other := range cfg.Pairs {
		if other.ID == pair.ID {
			continue
		}
		if other.Local == dest || pathInside(dest, other.Local) || pathInside(other.Local, dest) {
			return fmt.Errorf("%s overlaps %s", dest, other.Local)
		}
		for _, path := range other.FolderLocals {
			if path == dest || pathInside(dest, path) || pathInside(path, dest) {
				return fmt.Errorf("%s overlaps %s", dest, path)
			}
		}
	}
	for _, path := range pair.FolderLocals {
		if path == dest || pathInside(dest, path) || pathInside(path, dest) {
			return fmt.Errorf("%s overlaps %s", dest, path)
		}
	}
	if st, err := os.Stat(dest); err == nil {
		if !st.IsDir() {
			return fmt.Errorf("%s is not a folder", dest)
		}
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	parent := filepath.Dir(dest)
	if st, err := os.Stat(parent); err != nil || !st.IsDir() {
		return fmt.Errorf("%s is not available", parent)
	}
	return nil
}

func SetRootLocation(pairID, dest string) error {
	if bisyncRunning() {
		return fmt.Errorf("stop CloudSync sync before changing an account location")
	}
	cfg, err := EnsureConfig()
	if err != nil {
		return err
	}
	pair := PairByID(cfg, pairID)
	if pair == nil {
		return fmt.Errorf("unknown pair: %s", pairID)
	}
	dest, err = cleanFolderPath(dest)
	if err != nil {
		return err
	}
	if dest == pair.Local {
		return nil
	}
	if err := validateRootLocation(cfg, *pair, dest); err != nil {
		return err
	}
	if err := ensureFolderLocation(dest); err != nil {
		return err
	}
	pair.Local = dest
	pair.NeedsResync = true
	if pair.Engine == "drive" {
		_ = ResetDriveState(pair.ID)
	}
	if err := SaveConfig(cfg); err != nil {
		return err
	}
	_ = SaveStatus(CollectStatus(DaemonRunning(), false, nil, nil))
	return nil
}

func SetFolderLocation(pairID, folder, dest string) error {
	folder = strings.TrimSpace(folder)
	if !validFolderName(folder) {
		return fmt.Errorf("invalid folder")
	}
	if bisyncRunning() {
		return fmt.Errorf("stop CloudSync sync before changing a folder location")
	}
	cfg, err := EnsureConfig()
	if err != nil {
		return err
	}
	pair := PairByID(cfg, pairID)
	if pair == nil {
		return fmt.Errorf("unknown pair: %s", pairID)
	}
	dest = strings.TrimSpace(dest)
	if dest == "" || strings.EqualFold(dest, "default") {
		dest = DefaultFolderLocal(*pair, folder)
	} else {
		dest, err = cleanFolderPath(dest)
		if err != nil {
			return err
		}
	}
	current := FolderLocal(*pair, folder)
	if dest == current {
		return nil
	}
	if err := validateFolderLocation(cfg, *pair, folder, dest); err != nil {
		return err
	}
	if err := ensureFolderLocation(dest); err != nil {
		return err
	}
	if pair.FolderLocals == nil {
		pair.FolderLocals = map[string]string{}
	}
	if dest == DefaultFolderLocal(*pair, folder) {
		delete(pair.FolderLocals, folder)
		if len(pair.FolderLocals) == 0 {
			pair.FolderLocals = nil
		}
	} else {
		pair.FolderLocals[folder] = dest
	}
	pair.NeedsResync = true
	ClearFolderSynced(pair.ID, folder)
	if pair.Engine == "drive" {
		_ = ResetDriveState(pair.ID)
	}
	if err := SaveConfig(cfg); err != nil {
		return err
	}
	if len(pairFilterNames(*pair)) > 0 {
		return WritePairFilters(*pair)
	}
	return nil
}

func ListRootFolders(pair Pair) ([]map[string]any, error) {
	found := map[string]map[string]bool{}
	add := func(name, side string) {
		name = strings.TrimSuffix(strings.TrimSpace(name), "/")
		if name == "" || strings.HasPrefix(name, ".") {
			return
		}
		if found[name] == nil {
			found[name] = map[string]bool{}
		}
		found[name][side] = true
	}
	entries, err := os.ReadDir(pair.Local)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			add(entry.Name(), "local")
		}
	}
	for _, folder := range relocatedFolders(pair) {
		if st, err := os.Stat(FolderLocal(pair, folder)); err == nil && st.IsDir() {
			add(folder, "local")
		}
	}
	if RemoteReady(pair) {
		stdout, stderr, code, runErr := runRclone(45*time.Second, "lsf", RemoteSpec(pair), "--dirs-only", "--max-depth", "1")
		if runErr != nil {
			return nil, runErr
		}
		if code != 0 {
			msg := strings.TrimSpace(stderr)
			if msg == "" {
				msg = "could not list Drive folders"
			}
			return nil, fmt.Errorf("%s", lastLine(msg))
		}
		for _, line := range strings.Split(stdout, "\n") {
			add(line, "remote")
		}
	}
	names := make([]string, 0, len(found))
	for name := range found {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]map[string]any, 0, len(names))
	for _, name := range names {
		out = append(out, map[string]any{
			"name":     name,
			"included": !excluded(pair, name),
			"local":    found[name]["local"],
			"remote":   found[name]["remote"],
			"path":     FolderLocal(pair, name),
			"moved":    relocated(pair, name),
		})
	}
	return out, nil
}

func loadQuotaCache() quotaCache {
	var cache quotaCache
	_ = ReadJSON(QuotaFile(), &cache)
	if cache.Accounts == nil {
		cache.Accounts = map[string]quotaEntry{}
	}
	return cache
}

func AccountQuota(pair Pair) (quotaEntry, bool) {
	cache := loadQuotaCache()
	entry, ok := cache.Accounts[pair.ID]
	if ok && time.Now().Unix()-entry.At < 60 && entry.Total > 0 {
		return entry, true
	}
	if !RemoteReady(pair) {
		return entry, ok && entry.Total > 0
	}
	stdout, _, code, err := runRclone(20*time.Second, "about", RemoteSpec(pair), "--json")
	if err != nil || code != 0 {
		return entry, ok && entry.Total > 0
	}
	var raw struct {
		Used  int64 `json:"used"`
		Total int64 `json:"total"`
		Free  int64 `json:"free"`
	}
	if json.Unmarshal([]byte(stdout), &raw) != nil || raw.Total <= 0 {
		return entry, ok && entry.Total > 0
	}
	entry = quotaEntry{Used: raw.Used, Total: raw.Total, Free: raw.Free, At: time.Now().Unix()}
	cache.Accounts[pair.ID] = entry
	_ = WriteJSON(QuotaFile(), cache)
	return entry, true
}

func formatByteSize(n int64) string {
	value := float64(n)
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1048576:
		return fmt.Sprintf("%.1f KB", value/1024)
	case n < 1073741824:
		return fmt.Sprintf("%.1f MB", value/1048576)
	case n < 1099511627776:
		return fmt.Sprintf("%.1f GB", value/1073741824)
	default:
		return fmt.Sprintf("%.2f TB", value/1099511627776)
	}
}

func bisyncRunning() bool {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline"))
		if err != nil {
			continue
		}
		cmdline := strings.ReplaceAll(string(raw), "\x00", " ")
		if strings.Contains(cmdline, "rclone") && strings.Contains(cmdline, " bisync ") && strings.Contains(cmdline, RcloneConfigFile()) {
			return true
		}
	}
	return false
}

func freshLog(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	return time.Since(info.ModTime()) < 20*time.Second
}

func tailFile(path string, max int64) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return ""
	}
	start := info.Size() - max
	if start < 0 {
		start = 0
	}
	if _, err := f.Seek(start, 0); err != nil {
		return ""
	}
	buf := make([]byte, info.Size()-start)
	n, _ := f.Read(buf)
	return string(buf[:n])
}

func pairForBisync() (*Pair, string) {
	cfg, err := LoadConfig()
	if err != nil {
		return nil, ""
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, ""
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline"))
		if err != nil {
			continue
		}
		cmdline := strings.ReplaceAll(string(raw), "\x00", " ")
		if !strings.Contains(cmdline, " bisync ") {
			continue
		}
		for i := range cfg.Pairs {
			pair := &cfg.Pairs[i]
			for _, folder := range relocatedFolders(*pair) {
				local := FolderLocal(*pair, folder)
				if local != "" && strings.Contains(cmdline, local) {
					return pair, local
				}
			}
			if pair.Local != "" && strings.Contains(cmdline, pair.Local) {
				return pair, pair.Local
			}
		}
	}
	return nil, ""
}

func LiveTransfers() []map[string]any {
	if !bisyncRunning() {
		return nil
	}
	pair, local := pairForBisync()
	if pair == nil || local == "" {
		return nil
	}
	paths := []string{TransferLogFile(), "/tmp/cloudsync-bootstrap/bootstrap.log"}
	var text string
	for _, path := range paths {
		if freshLog(path) {
			text = tailFile(path, 256*1024)
			if text != "" {
				break
			}
		}
	}
	if text == "" {
		return nil
	}
	lines := strings.Split(text, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		stats := ParseStatsLine(lines[i])
		if stats == nil {
			continue
		}
		return ActivitySideFiles(stats, text, *pair, local)
	}
	return nil
}

func SetNeedsResync(pairID string) error {
	cfg, err := LoadConfig()
	if err != nil {
		return err
	}
	pair := PairByID(cfg, pairID)
	if pair == nil || pair.NeedsResync {
		return nil
	}
	pair.NeedsResync = true
	return SaveConfig(cfg)
}

func MarkSideNeedsResync(side SyncSide) {
	if side.Folder != "" {
		ClearFolderSynced(side.Pair.ID, side.Folder)
		return
	}
	_ = SetNeedsResync(side.Pair.ID)
}

func ClearNeedsResync(pairID string) error {
	cfg, err := LoadConfig()
	if err != nil {
		return err
	}
	pair := PairByID(cfg, pairID)
	if pair == nil || !pair.NeedsResync {
		return nil
	}
	pair.NeedsResync = false
	return SaveConfig(cfg)
}
