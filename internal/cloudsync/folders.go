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

func filtersDigest(pair Pair) (string, error) {
	raw, err := os.ReadFile(FiltersFor(pair))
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
	if len(pair.Exclude) == 0 {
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
	names := append([]string{}, pair.Exclude...)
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
	if err := SaveConfig(cfg); err != nil {
		return err
	}
	if len(pair.Exclude) > 0 {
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

func pairForBisync() *Pair {
	cfg, err := LoadConfig()
	if err != nil {
		return nil
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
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
			if strings.Contains(cmdline, cfg.Pairs[i].Local) {
				return &cfg.Pairs[i]
			}
		}
	}
	return nil
}

func LiveTransfers() []map[string]any {
	if !bisyncRunning() {
		return nil
	}
	pair := pairForBisync()
	if pair == nil {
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
		return TransferringFiles(stats, *pair)
	}
	return nil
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
