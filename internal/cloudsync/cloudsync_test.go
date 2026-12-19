package cloudsync

import (
	"os"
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
