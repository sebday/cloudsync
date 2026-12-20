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

func TestBisyncArgs(t *testing.T) {
	pair := DefaultPairs()[0]
	args := strings.Join(BisyncArgs(pair, true, true), " ")
	for _, needle := range []string{
		"bisync",
		"/mnt/googlehome",
		"gdrive-home:",
		"--filters-file",
		"--check-access",
		"--check-filename RCLONE_TEST",
		"--max-delete 25",
		"--drive-skip-gdocs",
		"--drive-skip-dangling-shortcuts",
		"--dry-run",
		"--resync",
		"--resync-mode newer",
	} {
		if !strings.Contains(args, needle) {
			t.Fatalf("missing %q in %s", needle, args)
		}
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
