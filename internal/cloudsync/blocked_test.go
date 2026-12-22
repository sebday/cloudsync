package cloudsync

import (
	"os"
	"strings"
	"testing"
)

func TestAbusivePathFromLog(t *testing.T) {
	line := `{"level":"error","msg":"Failed to copy: failed to open source object: open file failed: use the --drive-acknowledge-abuse flag to download this file: googleapi: Error 403: This file has been identified as malware or spam and cannot be downloaded","object":"Desktop/setup [flagged].zip"}`
	got := abusivePathFromLine(line)
	if got != "Desktop/setup [flagged].zip" {
		t.Fatalf("got %q", got)
	}
	if abusivePathFromLine(`{"level":"error","msg":"Bisync critical error: failed to open source object","object":"copy2to1"}`) != "" {
		t.Fatal("non-abuse errors should not record a path")
	}
	if abusivePathFromLine(`{"level":"error","msg":"use the --drive-acknowledge-abuse flag to download this file","object":"copy2to1"}`) != "" {
		t.Fatal("rclone step names are not file paths")
	}
}

func TestRuntimeFiltersSkipBlockedFile(t *testing.T) {
	configDir := t.TempDir()
	stateDir := t.TempDir()
	t.Setenv("CLOUDSYNC_CONFIG", configDir)
	t.Setenv("CLOUDSYNC_STATE", stateDir)
	if err := os.WriteFile(FiltersFile(), []byte(DefaultFilters), 0o600); err != nil {
		t.Fatal(err)
	}
	side := SyncSide{Pair: Pair{ID: "home"}}
	added, err := AddBlockedFile(side, "Desktop/setup [flagged].zip")
	if err != nil || !added {
		t.Fatalf("add blocked file: added=%v err=%v", added, err)
	}
	path, err := WriteRuntimeFilters(side)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if !strings.Contains(text, `- /Desktop/setup \[flagged\].zip`) {
		t.Fatalf("blocked file missing from runtime filters: %s", text)
	}
	if !strings.Contains(text, "*.gdoc") {
		t.Fatal("runtime filters dropped shared rules")
	}
	userFilters, err := os.ReadFile(FiltersFile())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(userFilters), "flagged") {
		t.Fatal("blocked file was written into the user filters")
	}
}

func TestBlockedFileChangeRequiresResync(t *testing.T) {
	configDir := t.TempDir()
	stateDir := t.TempDir()
	t.Setenv("CLOUDSYNC_CONFIG", configDir)
	t.Setenv("CLOUDSYNC_STATE", stateDir)
	if err := os.WriteFile(FiltersFile(), []byte(DefaultFilters), 0o600); err != nil {
		t.Fatal(err)
	}
	pair := Pair{ID: "home"}
	if _, err := WriteRuntimeFilters(SyncSide{Pair: pair}); err != nil {
		t.Fatal(err)
	}
	if err := SaveFiltersHash(pair); err != nil {
		t.Fatal(err)
	}
	if FiltersChanged(pair) {
		t.Fatal("saved runtime filters should match")
	}
	if _, err := AddBlockedFile(SyncSide{Pair: pair}, "notes/bad.zip"); err != nil {
		t.Fatal(err)
	}
	if !FiltersChanged(pair) {
		t.Fatal("a newly blocked file should require a resync")
	}
}

func TestDriveAbuseError(t *testing.T) {
	err := errString("download abc failed (403): {\"error\":{\"errors\":[{\"reason\":\"cannotDownloadAbusiveFile\"}]}}")
	if !isDriveAbuseError(err) {
		t.Fatal("expected abuse error")
	}
	if isDriveAbuseError(errString("download abc failed (500): backend error")) {
		t.Fatal("ordinary download errors should still stop the sync")
	}
}

type errString string

func (e errString) Error() string { return string(e) }
