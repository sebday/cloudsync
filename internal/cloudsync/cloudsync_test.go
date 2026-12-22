package cloudsync

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultFiltersKeepAccessMarker(t *testing.T) {
	if strings.Contains(DefaultFilters, "RCLONE_TEST") {
		t.Fatal("filters must leave RCLONE_TEST visible for bisync --check-access")
	}
	for _, needle := range []string{"*.gdoc", "*.gsheet", "*.gdsheet", "*.gddoc", "*.gdslides", "*.gdlink", "*.gdform", ".insync/**", ".DS_Store"} {
		if !strings.Contains(DefaultFilters, needle) {
			t.Fatalf("missing filter %s", needle)
		}
	}
}

func TestDefaultConfigHasNoAccounts(t *testing.T) {
	cfg := DefaultConfig()
	if len(cfg.Pairs) != 0 {
		t.Fatalf("default config should start with no accounts, got %+v", cfg.Pairs)
	}
}

func TestAddAndRemovePair(t *testing.T) {
	configDir := t.TempDir()
	stateDir := t.TempDir()
	t.Setenv("CLOUDSYNC_CONFIG", configDir)
	t.Setenv("CLOUDSYNC_STATE", stateDir)
	local := filepath.Join(t.TempDir(), "Drive")
	pair, err := AddPair("Work Drive", local)
	if err != nil {
		t.Fatal(err)
	}
	if pair.ID != "work-drive" || pair.Remote != "gdrive-work-drive" || pair.Local != local || pair.Email != "" {
		t.Fatalf("unexpected pair: %+v", pair)
	}
	if _, err := os.Stat(local); err != nil {
		t.Fatal("local folder should be created")
	}
	second, err := AddPair("Work Drive", filepath.Join(t.TempDir(), "Other"))
	if err != nil {
		t.Fatal(err)
	}
	if second.ID != "work-drive-2" {
		t.Fatalf("duplicate name should get a unique id, got %s", second.ID)
	}
	loaded, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Pairs) != 2 {
		t.Fatalf("expected 2 accounts, got %+v", loaded.Pairs)
	}
	if err := RemovePair("work-drive"); err != nil {
		t.Fatal(err)
	}
	loaded, err = LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Pairs) != 1 || loaded.Pairs[0].ID != "work-drive-2" {
		t.Fatalf("remove left %+v", loaded.Pairs)
	}
}

func TestLoadConfigKeepsEmptyAccounts(t *testing.T) {
	configDir := t.TempDir()
	stateDir := t.TempDir()
	t.Setenv("CLOUDSYNC_CONFIG", configDir)
	t.Setenv("CLOUDSYNC_STATE", stateDir)
	if err := WriteJSON(ConfigFile(), Config{IntervalSec: 120, Pairs: []Pair{}}); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Pairs) != 0 {
		t.Fatalf("empty account list was replaced: %+v", cfg.Pairs)
	}
}

func TestBisyncArgs(t *testing.T) {
	t.Setenv("CLOUDSYNC_CONFIG", t.TempDir())
	t.Setenv("CLOUDSYNC_STATE", t.TempDir())
	pair := Pair{ID: "home", Local: "/tmp/GoogleDrive", Remote: "gdrive-home"}
	args := strings.Join(BisyncArgs(pair, true, true), " ")
	for _, needle := range []string{
		"bisync",
		"/tmp/GoogleDrive",
		"gdrive-home:",
		"--filters-file",
		"--check-access",
		"--check-filename RCLONE_TEST",
		"--max-delete 100",
		"--drive-skip-gdocs",
		"--drive-skip-dangling-shortcuts",
		"--dry-run",
		"--resync",
		"--resync-mode newer",
		"-vv",
	} {
		if !strings.Contains(args, needle) {
			t.Fatalf("missing %q in %s", needle, args)
		}
	}
	if strings.Contains(args, "--max-delete 25") {
		t.Fatalf("bisync still uses the 25 percent delete cap: %s", args)
	}
}

func TestPairFiltersExcludeRootFolder(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLOUDSYNC_CONFIG", dir)
	if err := os.WriteFile(FiltersFile(), []byte(DefaultFilters), 0o600); err != nil {
		t.Fatal(err)
	}
	pair := Pair{ID: "home", Exclude: []string{"Music"}}
	if err := WritePairFilters(pair); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(PairFiltersFile("home"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if !strings.Contains(text, "- /Music/**") || !strings.Contains(text, "- /Music\n") {
		t.Fatalf("missing music exclude in %s", text)
	}
	if !strings.Contains(text, "*.gdoc") {
		t.Fatal("pair filters dropped shared rules")
	}
	if got := FiltersFor(Pair{ID: "home"}); got != FiltersFile() {
		t.Fatalf("empty exclude should keep shared filters, got %s", got)
	}
}

func TestEscapeFilter(t *testing.T) {
	if got := escapeFilter("a*b"); got != `a\*b` {
		t.Fatalf("got %s", got)
	}
}

func TestRemoteSpec(t *testing.T) {
	if got := RemoteSpec(Pair{Remote: "gdrive-home"}); got != "gdrive-home:" {
		t.Fatalf("got %s", got)
	}
	if got := RemoteSpec(Pair{Remote: "gdrive-work", RemotePath: "/docs/"}); got != "gdrive-work:docs" {
		t.Fatalf("got %s", got)
	}
}

func TestLoadConfigRejectsInvalidJSON(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLOUDSYNC_CONFIG", dir)
	if err := os.WriteFile(ConfigFile(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(); err == nil {
		t.Fatal("expected invalid config to fail")
	}
}

func TestFiltersChangedAfterSave(t *testing.T) {
	configDir := t.TempDir()
	stateDir := t.TempDir()
	t.Setenv("CLOUDSYNC_CONFIG", configDir)
	t.Setenv("CLOUDSYNC_STATE", stateDir)
	if err := os.WriteFile(FiltersFile(), []byte(DefaultFilters), 0o600); err != nil {
		t.Fatal(err)
	}
	pair := Pair{ID: "home"}
	if FiltersChanged(pair) {
		t.Fatal("missing hash should not force a resync")
	}
	if err := SaveFiltersHash(pair); err != nil {
		t.Fatal(err)
	}
	if FiltersChanged(pair) {
		t.Fatal("saved hash should match")
	}
	if err := os.WriteFile(FiltersFile(), []byte(DefaultFilters+"\n- /Videos/**\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !FiltersChanged(pair) {
		t.Fatal("filter edit should require a resync")
	}
}

func TestWalkLocalTotalsSkipsExcludedRoot(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(root+"/Keep", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(root+"/Videos", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(root+"/Keep/a.txt", []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(root+"/Videos/b.txt", []byte("skip-me"), 0o644); err != nil {
		t.Fatal(err)
	}
	files, nbytes := WalkLocalTotals(root, []string{"Videos"})
	if files != 1 || nbytes != 4 {
		t.Fatalf("got files=%d bytes=%d", files, nbytes)
	}
}

func TestFolderRemoteSpec(t *testing.T) {
	pair := Pair{Remote: "gdrive-home"}
	if got := FolderRemoteSpec(pair, "Videos"); got != "gdrive-home:Videos" {
		t.Fatalf("got %s", got)
	}
}

func TestRelocatedFolderExcludedFromMainFilters(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLOUDSYNC_CONFIG", dir)
	if err := os.WriteFile(FiltersFile(), []byte(DefaultFilters), 0o600); err != nil {
		t.Fatal(err)
	}
	pair := Pair{ID: "home", Remote: "gdrive-home", Local: "/mnt/googlehome", FolderLocals: map[string]string{"Videos": "/mnt/external/Videos"}}
	if err := WritePairFilters(pair); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(PairFiltersFile("home"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if !strings.Contains(text, "- /Videos/**") || !strings.Contains(text, "- /Videos\n") {
		t.Fatalf("relocated folder missing from main filters: %s", text)
	}
	sides := SyncSides(pair)
	if len(sides) != 2 || sides[1].Local != "/mnt/external/Videos" || sides[1].Remote != "gdrive-home:Videos" {
		t.Fatalf("unexpected sides: %+v", sides)
	}
}

func TestSetFolderLocationLinksWithoutMovingFiles(t *testing.T) {
	if bisyncRunning() {
		t.Skip("live bisync is running")
	}
	configDir := t.TempDir()
	stateDir := t.TempDir()
	root := t.TempDir()
	t.Setenv("CLOUDSYNC_CONFIG", configDir)
	t.Setenv("CLOUDSYNC_STATE", stateDir)
	local := filepathJoin(root, "home")
	dest := filepathJoin(root, "external", "Videos")
	if err := os.MkdirAll(filepathJoin(local, "Videos"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepathJoin(root, "external"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepathJoin(local, "Videos", "clip.txt"), []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Pairs: []Pair{{ID: "home", Local: local, Remote: "gdrive-home"}}}
	if err := SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if err := SetFolderLocation("home", "Videos", dest); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepathJoin(local, "Videos", "clip.txt")); err != nil {
		t.Fatal("source folder should stay in place")
	}
	if _, err := os.Stat(dest); err != nil {
		t.Fatal("linked folder should exist")
	}
	if _, err := os.Stat(filepathJoin(dest, "clip.txt")); !os.IsNotExist(err) {
		t.Fatal("source files should not be copied to the new location")
	}
	loaded, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Pairs[0].FolderLocals["Videos"] != dest {
		t.Fatalf("location not saved: %+v", loaded.Pairs[0].FolderLocals)
	}
	if err := SetFolderLocation("home", "Videos", "default"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepathJoin(local, "Videos", "clip.txt")); err != nil {
		t.Fatal(err)
	}
	loaded, err = LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Pairs[0].FolderLocals["Videos"] != "" {
		t.Fatalf("root location not restored: %+v", loaded.Pairs[0].FolderLocals)
	}
}

func TestSetFolderLocationAllowsOccupiedDestination(t *testing.T) {
	if bisyncRunning() {
		t.Skip("live bisync is running")
	}
	configDir := t.TempDir()
	stateDir := t.TempDir()
	root := t.TempDir()
	t.Setenv("CLOUDSYNC_CONFIG", configDir)
	t.Setenv("CLOUDSYNC_STATE", stateDir)
	local := filepathJoin(root, "home")
	dest := filepathJoin(root, "external", "Videos")
	if err := os.MkdirAll(filepathJoin(local, "Videos"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepathJoin(local, "Videos", "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepathJoin(dest, "b.txt"), []byte("b"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Pairs: []Pair{{ID: "home", Local: local, Remote: "gdrive-home"}}}
	if err := SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if err := SetFolderLocation("home", "Videos", dest); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepathJoin(local, "Videos", "a.txt")); err != nil {
		t.Fatal("source file was moved")
	}
	if _, err := os.Stat(filepathJoin(dest, "b.txt")); err != nil {
		t.Fatal("destination file was changed")
	}
	loaded, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Pairs[0].FolderLocals["Videos"] != dest {
		t.Fatalf("location not saved: %+v", loaded.Pairs[0].FolderLocals)
	}
}

func filepathJoin(parts ...string) string {
	return filepath.Join(parts...)
}

func TestExcludedPath(t *testing.T) {
	pair := Pair{Exclude: []string{"Videos"}}
	if !excludedPath(pair, "Videos/TV/show.mkv") || excludedPath(pair, "Music/a.mp3") {
		t.Fatal("exclude should apply to the root folder only")
	}
}

func TestSetRcloneRemoteKeys(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLOUDSYNC_CONFIG", dir)
	raw := "[gdrive-home]\ntype = drive\ntoken = keep\n\n[gdrive-work]\ntype = drive\n"
	if err := os.WriteFile(RcloneConfigFile(), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := setRcloneRemoteKeys("gdrive-home", map[string]string{"client_id": "id", "client_secret": "secret"}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(RcloneConfigFile())
	if err != nil {
		t.Fatal(err)
	}
	text := string(got)
	if !strings.Contains(text, "token = keep") || !strings.Contains(text, "client_id = id") || !strings.Contains(text, "[gdrive-work]") {
		t.Fatalf("unexpected config:\n%s", text)
	}
	if strings.Contains(text, "client_secret = secret\n\n[gdrive-work]") == false && !strings.Contains(text, "client_secret = secret") {
		t.Fatalf("secret was not written")
	}
}

func TestRecentNameFromLog(t *testing.T) {
	copied := `{"time":"2026-12-20T11:24:44.25517455Z","level":"info","msg":"Copied (replaced existing)","size":62979,"object":"Music/.evoplayer/playlists/all.m3u","objectType":"*local.Object","source":"operations/copy.go:387"}`
	if got := RecentNameFromLog(copied); got != "all.m3u" {
		t.Fatalf("copied json name = %q", got)
	}
	updated := `{"level":"info","msg":"Updated modification time in destination","object":"Notes/.obsidian/workspace.json","source":"operations/operations.go:355"}`
	if got := RecentNameFromLog(updated); got != "workspace.json" {
		t.Fatalf("updated json name = %q", got)
	}
	stats := `{"level":"info","msg":"1.246 MiB / 1.246 MiB, 100%","stats":{"transfers":5},"source":"accounting/stats.go:554"}`
	if got := RecentNameFromLog(stats); got != "" {
		t.Fatalf("stats line should not become a recent name, got %q", got)
	}
	if got := RecentNameFromLog("Copied: Music/song.mp3"); got != "song.mp3" {
		t.Fatalf("plain log name = %q", got)
	}
}

func TestActivityNameFromLog(t *testing.T) {
	checked := `{"level":"debug","msg":"Unchanged skipping","object":"Documents/notes.txt"}`
	if got := ActivityNameFromLog(checked); got != "Documents/notes.txt" {
		t.Fatalf("checked name = %q", got)
	}
	march := `{"level":"debug","msg":"both path1 and path2 Music/song.mp3"}`
	if got := ActivityNameFromLog(march); got != "Music/song.mp3" {
		t.Fatalf("march name = %q", got)
	}
	stats := `{"level":"info","msg":"0 B / 0 B","stats":{"listed":12,"checks":4}}`
	if got := ActivityNameFromLog(stats); got != "" {
		t.Fatalf("stats line should not become an activity name, got %q", got)
	}
	marker := `{"level":"debug","msg":"Unchanged skipping","object":"RCLONE_TEST"}`
	if got := ActivityNameFromLog(marker); got != "" {
		t.Fatalf("marker should be skipped, got %q", got)
	}
	lock := `{"level":"info","msg":"Lock file found, but it expired","object":"/home/seb/.cache/rclone/bisync/mnt_googlehome..gdrive-home_.lck"}`
	if got := ActivityNameFromLog(lock); got != "" {
		t.Fatalf("lock file should be skipped, got %q", got)
	}
	stamp := `{"level":"debug","msg":"modification time the same (differ by 0s, within tolerance 1ns)","object":"2024-12-10 11:34:46.506000041 +0000 UTC"}`
	if got := ActivityNameFromLog(stamp); got != "" {
		t.Fatalf("timestamp object should be skipped, got %q", got)
	}
	filtered := FilterActivityFiles([]map[string]any{
		{"name": "2024-12-10 11:34:46.506000041 +0000 UTC"},
		{"name": "notes.txt"},
	})
	if len(filtered) != 1 || filtered[0]["name"] != "notes.txt" {
		t.Fatalf("filtered activity = %#v", filtered)
	}
}

func TestActivitySideFilesShowsReadsAndTransfers(t *testing.T) {
	pair := Pair{ID: "home", Local: "/mnt/googlehome"}
	stats := map[string]any{
		"listed": float64(1200),
		"checks": float64(340),
		"transferring": []any{
			map[string]any{"name": "Films/clip.mkv", "bytes": float64(50), "size": float64(100), "percentage": float64(50), "srcFs": "/mnt/external/Videos", "dstFs": "gdrive-home:Videos"},
		},
		"checking": []any{"Documents/notes.txt"},
	}
	logText := strings.Join([]string{
		`{"level":"debug","msg":"Unchanged skipping","object":"Music/song.mp3"}`,
		`{"level":"debug","msg":"both path1 and path2 Pictures/photo.jpg"}`,
	}, "\n")
	rows := ActivitySideFiles(stats, logText, pair, pair.Local)
	if len(rows) < 3 {
		t.Fatalf("expected transfer and reading rows, got %#v", rows)
	}
	if rows[0]["name"] != "clip.mkv" || rows[0]["action"] != "syncing" || rows[0]["direction"] != "up" || rows[0]["percent"] != 50 {
		t.Fatalf("first row should be the upload, got %#v", rows[0])
	}
	if transferDirection(map[string]any{"srcFs": "gdrive-home:Videos", "dstFs": "/mnt/external/Videos"}) != "down" {
		t.Fatal("expected download direction")
	}
	foundRead := false
	for _, row := range rows {
		if row["action"] == "reading" {
			foundRead = true
		}
	}
	if !foundRead {
		t.Fatalf("expected a reading row, got %#v", rows)
	}

	scanLog := `{"level":"info","msg":"Lock file found, but it expired","object":"/home/seb/.cache/rclone/bisync/mnt_googlehome..gdrive-home_.lck"}`
	scan := ActivitySideFiles(map[string]any{"listed": float64(47525), "checks": float64(16581)}, scanLog, pair, pair.Local)
	if len(scan) != 1 || scan[0]["name"] != "reading files" {
		t.Fatalf("scan fallback = %#v", scan)
	}
	detail, _ := scan[0]["detail"].(string)
	if !strings.Contains(detail, "47,525 listed") || !strings.Contains(detail, "16,581 checked") {
		t.Fatalf("scan detail = %q", detail)
	}

	many := make([]any, 0, 14)
	for i := 0; i < 14; i++ {
		many = append(many, map[string]any{
			"name":       "Films/clip-" + string(rune('a'+i)) + ".mkv",
			"bytes":      float64(10),
			"size":       float64(20),
			"percentage": float64(50),
			"srcFs":      "/mnt/external/Videos",
			"dstFs":      "gdrive-home:Videos",
		})
	}
	rows = ActivitySideFiles(map[string]any{"transferring": many}, "", pair, "/mnt/external/Videos")
	if len(rows) != 14 {
		t.Fatalf("expected every active transfer, got %d", len(rows))
	}
	path, _ := rows[0]["path"].(string)
	if path != "/mnt/external/Videos/Films/clip-a.mkv" {
		t.Fatalf("relocated activity path = %q", path)
	}
}

func TestMarkSideNeedsResync(t *testing.T) {
	configDir := t.TempDir()
	stateDir := t.TempDir()
	t.Setenv("CLOUDSYNC_CONFIG", configDir)
	t.Setenv("CLOUDSYNC_STATE", stateDir)
	cfg := Config{Pairs: []Pair{{ID: "home", Local: "/mnt/googlehome", Remote: "gdrive-home"}}}
	if err := SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if err := MarkFolderSynced("home", "Videos"); err != nil {
		t.Fatal(err)
	}
	MarkSideNeedsResync(SyncSide{Pair: cfg.Pairs[0], Folder: "Videos"})
	if FolderSynced("home", "Videos") {
		t.Fatal("folder sync marker should be cleared after a critical abort")
	}
	MarkSideNeedsResync(SyncSide{Pair: cfg.Pairs[0]})
	loaded, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if !loaded.Pairs[0].NeedsResync {
		t.Fatal("pair should need a resync after a critical abort")
	}
}

func TestSetFolderIncludedClearsRelocatedSyncMarker(t *testing.T) {
	if bisyncRunning() {
		t.Skip("live bisync is running")
	}
	configDir := t.TempDir()
	stateDir := t.TempDir()
	root := t.TempDir()
	t.Setenv("CLOUDSYNC_CONFIG", configDir)
	t.Setenv("CLOUDSYNC_STATE", stateDir)
	local := filepath.Join(root, "home")
	dest := filepath.Join(root, "external", "Videos")
	if err := os.MkdirAll(local, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Pairs: []Pair{{
		ID:           "home",
		Local:        local,
		Remote:       "gdrive-home",
		FolderLocals: map[string]string{"Videos": dest},
	}}}
	if err := SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if err := MarkFolderSynced("home", "Videos"); err != nil {
		t.Fatal(err)
	}
	if err := SetFolderIncluded("home", "Videos", false); err != nil {
		t.Fatal(err)
	}
	if FolderSynced("home", "Videos") {
		t.Fatal("excluding a relocated folder should clear its sync marker")
	}
}

func TestSetRootLocation(t *testing.T) {
	if bisyncRunning() {
		t.Skip("live bisync is running")
	}
	configDir := t.TempDir()
	stateDir := t.TempDir()
	root := t.TempDir()
	t.Setenv("CLOUDSYNC_CONFIG", configDir)
	t.Setenv("CLOUDSYNC_STATE", stateDir)

	workDir := filepath.Join(root, "GoogleWork")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Pairs: []Pair{
		{ID: "home", Local: filepath.Join(root, "old-home"), Remote: "gdrive-home"},
		{ID: "work", Local: workDir, Remote: "gdrive-work"},
	}}
	if err := SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}

	if err := SetRootLocation("home", "relative/path"); err == nil {
		t.Fatal("expected error for relative path")
	}
	if err := SetRootLocation("home", workDir); err == nil {
		t.Fatal("expected error when overlapping another pair")
	}
	dest := filepath.Join(root, "GoogleHome")
	if err := SetRootLocation("home", dest); err != nil {
		t.Fatalf("SetRootLocation failed: %v", err)
	}
	if st, err := os.Stat(dest); err != nil || !st.IsDir() {
		t.Fatalf("expected destination directory %s to be created", dest)
	}
	loaded, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Pairs[0].Local != dest || !loaded.Pairs[0].NeedsResync {
		t.Fatalf("unexpected pair after SetRootLocation: %+v", loaded.Pairs[0])
	}
}
