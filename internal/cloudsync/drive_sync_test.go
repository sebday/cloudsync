package cloudsync

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type mockDriveHub struct {
	mu           sync.Mutex
	rootID       string
	nextID       int
	files        map[string]DriveFile
	blobs        map[string][]byte
	changes      []DriveChange
	failDownload map[string]error
}

func newMockDriveHub() *mockDriveHub {
	return &mockDriveHub{
		rootID: "root-id",
		files:  map[string]DriveFile{},
		blobs:  map[string][]byte{},
	}
}

func md5Hex(b []byte) string {
	s := md5.Sum(b)
	return hex.EncodeToString(s[:])
}

func (m *mockDriveHub) seedDir(name, parentID string) DriveFile {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextID++
	if parentID == "" {
		parentID = m.rootID
	}
	f := DriveFile{
		ID:           fmt.Sprintf("dir-%d", m.nextID),
		Name:         name,
		MimeType:     driveFolderMime,
		Parents:      []string{parentID},
		Version:      1,
		ModifiedTime: time.Now().UTC().Format(time.RFC3339Nano),
	}
	m.files[f.ID] = f
	cp := f
	m.changes = append(m.changes, DriveChange{FileID: f.ID, File: &cp})
	return f
}

func (m *mockDriveHub) seedFile(name, parentID string, content []byte) DriveFile {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextID++
	if parentID == "" {
		parentID = m.rootID
	}
	f := DriveFile{
		ID:             fmt.Sprintf("file-%d", m.nextID),
		Name:           name,
		MimeType:       "application/octet-stream",
		Parents:        []string{parentID},
		MD5Checksum:    md5Hex(content),
		Size:           int64(len(content)),
		Version:        1,
		HeadRevisionID: "rev-1",
		ModifiedTime:   time.Now().UTC().Format(time.RFC3339Nano),
	}
	m.files[f.ID] = f
	m.blobs[f.ID] = append([]byte(nil), content...)
	cp := f
	m.changes = append(m.changes, DriveChange{FileID: f.ID, File: &cp})
	return f
}

func (m *mockDriveHub) seedGoogleDoc(name, parentID string) DriveFile {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextID++
	if parentID == "" {
		parentID = m.rootID
	}
	f := DriveFile{
		ID:           fmt.Sprintf("gdoc-%d", m.nextID),
		Name:         name,
		MimeType:     "application/vnd.google-apps.document",
		Parents:      []string{parentID},
		Version:      1,
		ModifiedTime: time.Now().UTC().Format(time.RFC3339Nano),
	}
	m.files[f.ID] = f
	cp := f
	m.changes = append(m.changes, DriveChange{FileID: f.ID, File: &cp})
	return f
}

func (m *mockDriveHub) GetRootID(context.Context) (string, error) { return m.rootID, nil }

func (m *mockDriveHub) GetStartPageToken(context.Context) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return strconv.Itoa(len(m.changes)), nil
}

func (m *mockDriveHub) ListAllFiles(context.Context) ([]DriveFile, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]DriveFile, 0, len(m.files))
	for _, f := range m.files {
		if !f.Trashed {
			out = append(out, f)
		}
	}
	return out, nil
}

func (m *mockDriveHub) ListChanges(_ context.Context, pageToken string) ([]DriveChange, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	idx, _ := strconv.Atoi(pageToken)
	if idx < 0 || idx > len(m.changes) {
		idx = len(m.changes)
	}
	out := make([]DriveChange, len(m.changes)-idx)
	copy(out, m.changes[idx:])
	return out, strconv.Itoa(len(m.changes)), nil
}

func (m *mockDriveHub) GetFileMeta(_ context.Context, fileID string) (DriveFile, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f, ok := m.files[fileID]
	if !ok {
		return DriveFile{}, fmt.Errorf("not found: %s", fileID)
	}
	return f, nil
}

func (m *mockDriveHub) DownloadFile(_ context.Context, fileID string, dst io.Writer, onProgress ProgressFunc) error {
	m.mu.Lock()
	if err := m.failDownload[fileID]; err != nil {
		m.mu.Unlock()
		return err
	}
	data, ok := m.blobs[fileID]
	m.mu.Unlock()
	if !ok {
		return fmt.Errorf("blob not found: %s", fileID)
	}
	n, err := dst.Write(data)
	if onProgress != nil {
		onProgress(int64(n), int64(len(data)))
	}
	return err
}

func (m *mockDriveHub) CreateFolder(_ context.Context, name, parentID string) (DriveFile, error) {
	return m.seedDir(name, parentID), nil
}

func (m *mockDriveHub) UploadNewFile(_ context.Context, name, parentID string, src io.Reader, _ int64, modTime time.Time, onProgress ProgressFunc) (DriveFile, error) {
	data, err := io.ReadAll(src)
	if err != nil {
		return DriveFile{}, err
	}
	if onProgress != nil {
		onProgress(int64(len(data)), int64(len(data)))
	}
	f := m.seedFile(name, parentID, data)
	if !modTime.IsZero() {
		m.mu.Lock()
		f.ModifiedTime = modTime.UTC().Format(time.RFC3339Nano)
		m.files[f.ID] = f
		m.mu.Unlock()
	}
	return f, nil
}

func (m *mockDriveHub) UpdateFileContent(_ context.Context, fileID string, src io.Reader, _ int64, modTime time.Time, onProgress ProgressFunc) (DriveFile, error) {
	data, err := io.ReadAll(src)
	if err != nil {
		return DriveFile{}, err
	}
	if onProgress != nil {
		onProgress(int64(len(data)), int64(len(data)))
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	f, ok := m.files[fileID]
	if !ok {
		return DriveFile{}, fmt.Errorf("not found: %s", fileID)
	}
	f.Version++
	f.HeadRevisionID = fmt.Sprintf("rev-%d", f.Version)
	f.MD5Checksum = md5Hex(data)
	f.Size = int64(len(data))
	if !modTime.IsZero() {
		f.ModifiedTime = modTime.UTC().Format(time.RFC3339Nano)
	}
	m.files[fileID] = f
	m.blobs[fileID] = append([]byte(nil), data...)
	cp := f
	m.changes = append(m.changes, DriveChange{FileID: f.ID, File: &cp})
	return f, nil
}

func (m *mockDriveHub) MoveRenameFile(_ context.Context, fileID, newName, addParent, _ string) (DriveFile, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f, ok := m.files[fileID]
	if !ok {
		return DriveFile{}, fmt.Errorf("not found: %s", fileID)
	}
	if newName != "" {
		f.Name = newName
	}
	if addParent != "" {
		f.Parents = []string{addParent}
	}
	f.Version++
	f.HeadRevisionID = fmt.Sprintf("rev-%d", f.Version)
	m.files[fileID] = f
	cp := f
	m.changes = append(m.changes, DriveChange{FileID: f.ID, File: &cp})
	return f, nil
}

func (m *mockDriveHub) TrashFile(_ context.Context, fileID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	f, ok := m.files[fileID]
	if !ok {
		return fmt.Errorf("not found: %s", fileID)
	}
	f.Trashed = true
	f.Version++
	m.files[fileID] = f
	cp := f
	m.changes = append(m.changes, DriveChange{FileID: f.ID, File: &cp})
	return nil
}

func TestDriveTwoMachineSyncInsyncSemantics(t *testing.T) {
	hub := newMockDriveHub()
	docsDir := hub.seedDir("Docs", hub.rootID)
	videosDir := hub.seedDir("Videos", hub.rootID)
	noteFile := hub.seedFile("notes.md", docsDir.ID, []byte("v1 from drive"))
	_ = hub.seedFile("big.mkv", videosDir.ID, []byte("excluded video"))
	_ = hub.seedGoogleDoc("Roadmap", docsDir.ID)

	shedRoot := t.TempDir()
	shedState := t.TempDir()
	laptopRoot := t.TempDir()
	laptopState := t.TempDir()

	// Shed already has identical notes.md on disk -> should adopt with 0 downloads!
	if err := os.MkdirAll(filepath.Join(shedRoot, "Docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shedRoot, "Docs", "notes.md"), []byte("v1 from drive"), 0o644); err != nil {
		t.Fatal(err)
	}

	shedPair := Pair{ID: "home", Name: "Home", Email: "seb@example.com", Local: shedRoot, Engine: "drive", Exclude: []string{"Videos"}}
	laptopPair := Pair{ID: "home", Name: "Home", Email: "seb@example.com", Local: laptopRoot, Engine: "drive", Exclude: []string{"Videos"}}
	fixedNow := func() time.Time { return time.Date(2026, 12, 22, 1, 0, 0, 0, time.UTC) }

	// 1. Initial sync on shed: adopts notes.md, skips excluded Videos, writes Roadmap.gdoc.
	t.Setenv("CLOUDSYNC_STATE", shedState)
	repShed, err := SyncDrivePair(context.Background(), hub, shedPair, DriveSyncOptions{Hostname: "shed", Now: fixedNow})
	if err != nil {
		t.Fatalf("shed initial sync: %v", err)
	}
	if repShed.Adopted != 1 || repShed.Downloaded != 0 || repShed.Uploaded != 0 || repShed.Conflicts != 0 {
		t.Fatalf("unexpected shed initial report: %+v", repShed)
	}
	if _, err := os.Stat(filepath.Join(shedRoot, "Docs", "Roadmap.gdoc")); err != nil {
		t.Fatalf("expected Roadmap.gdoc shortcut on shed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(shedRoot, "Videos", "big.mkv")); !os.IsNotExist(err) {
		t.Fatal("excluded Videos/big.mkv must not be downloaded")
	}

	// 2. Initial sync on laptop (empty dir): downloads notes.md, skips Videos.
	t.Setenv("CLOUDSYNC_STATE", laptopState)
	repLap, err := SyncDrivePair(context.Background(), hub, laptopPair, DriveSyncOptions{Hostname: "laptop", Now: fixedNow})
	if err != nil {
		t.Fatalf("laptop initial sync: %v", err)
	}
	if repLap.Downloaded != 1 || repLap.Conflicts != 0 {
		t.Fatalf("unexpected laptop initial report: %+v", repLap)
	}

	// 3. Shed edits notes.md -> uploads as version 2 of SAME file ID.
	t.Setenv("CLOUDSYNC_STATE", shedState)
	if err := os.WriteFile(filepath.Join(shedRoot, "Docs", "notes.md"), []byte("v2 edited on shed"), 0o644); err != nil {
		t.Fatal(err)
	}
	repShed, err = SyncDrivePair(context.Background(), hub, shedPair, DriveSyncOptions{Hostname: "shed", Now: fixedNow})
	if err != nil {
		t.Fatalf("shed upload sync: %v", err)
	}
	if repShed.Uploaded != 1 || repShed.Conflicts != 0 {
		t.Fatalf("expected 1 upload on shed, got %+v", repShed)
	}
	meta, _ := hub.GetFileMeta(context.Background(), noteFile.ID)
	if meta.Version != 2 {
		t.Fatalf("expected same file ID %s bumped to version 2, got %d", noteFile.ID, meta.Version)
	}

	// 4. Laptop (still holding v1 untouched!) syncs -> cleanly downloads v2 with ZERO conflict!
	t.Setenv("CLOUDSYNC_STATE", laptopState)
	repLap, err = SyncDrivePair(context.Background(), hub, laptopPair, DriveSyncOptions{Hostname: "laptop", Now: fixedNow})
	if err != nil {
		t.Fatalf("laptop pull sync: %v", err)
	}
	if repLap.Downloaded != 1 || repLap.Conflicts != 0 {
		t.Fatalf("expected clean download on laptop, got %+v", repLap)
	}
	got, _ := os.ReadFile(filepath.Join(laptopRoot, "Docs", "notes.md"))
	if string(got) != "v2 edited on shed" {
		t.Fatalf("laptop notes.md = %q", string(got))
	}

	// 5. True concurrent conflict: BOTH machines edit notes.md before syncing!
	if err := os.WriteFile(filepath.Join(shedRoot, "Docs", "notes.md"), []byte("v3 shed edit"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(laptopRoot, "Docs", "notes.md"), []byte("v3 laptop edit"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLOUDSYNC_STATE", shedState)
	if _, err := SyncDrivePair(context.Background(), hub, shedPair, DriveSyncOptions{Hostname: "shed", Now: fixedNow}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLOUDSYNC_STATE", laptopState)
	repLap, err = SyncDrivePair(context.Background(), hub, laptopPair, DriveSyncOptions{Hostname: "laptop", Now: fixedNow})
	if err != nil {
		t.Fatal(err)
	}
	if repLap.Conflicts != 1 {
		t.Fatalf("expected 1 true conflict on laptop, got %+v", repLap)
	}
	gotMain, _ := os.ReadFile(filepath.Join(laptopRoot, "Docs", "notes.md"))
	gotConflict, err := os.ReadFile(filepath.Join(laptopRoot, "Docs", "notes (conflict laptop 2026-12-22).md"))
	if err != nil {
		t.Fatalf("expected conflict copy on laptop: %v", err)
	}
	if string(gotMain) != "v3 shed edit" || string(gotConflict) != "v3 laptop edit" {
		t.Fatalf("conflict preservation failed: main=%q conflict=%q", string(gotMain), string(gotConflict))
	}

	// 6. Local rename on shed preserves Drive file ID (via inode) and moves cleanly on laptop!
	t.Setenv("CLOUDSYNC_STATE", shedState)
	// First let shed sync the conflict copy laptop uploaded.
	if _, err := SyncDrivePair(context.Background(), hub, shedPair, DriveSyncOptions{Hostname: "shed", Now: fixedNow}); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(shedRoot, "Docs", "notes.md"), filepath.Join(shedRoot, "Docs", "handbook.md")); err != nil {
		t.Fatal(err)
	}
	repShed, err = SyncDrivePair(context.Background(), hub, shedPair, DriveSyncOptions{Hostname: "shed", Now: fixedNow})
	if err != nil {
		t.Fatalf("shed rename sync: %v", err)
	}
	if repShed.Moved != 1 || repShed.Uploaded != 0 || repShed.Trashed != 0 {
		t.Fatalf("expected inode-tracked move on shed, got %+v", repShed)
	}
	meta, _ = hub.GetFileMeta(context.Background(), noteFile.ID)
	if meta.Name != "handbook.md" {
		t.Fatalf("expected same file ID renamed to handbook.md, got %q", meta.Name)
	}
	t.Setenv("CLOUDSYNC_STATE", laptopState)
	repLap, err = SyncDrivePair(context.Background(), hub, laptopPair, DriveSyncOptions{Hostname: "laptop", Now: fixedNow})
	if err != nil {
		t.Fatal(err)
	}
	if repLap.Moved != 1 {
		t.Fatalf("expected local move on laptop, got %+v", repLap)
	}
	if _, err := os.Stat(filepath.Join(laptopRoot, "Docs", "handbook.md")); err != nil {
		t.Fatalf("expected handbook.md on laptop: %v", err)
	}

	// 7. Safe delete on shed trashes on Drive and removes clean copy on laptop.
	t.Setenv("CLOUDSYNC_STATE", shedState)
	if err := os.Remove(filepath.Join(shedRoot, "Docs", "handbook.md")); err != nil {
		t.Fatal(err)
	}
	repShed, err = SyncDrivePair(context.Background(), hub, shedPair, DriveSyncOptions{Hostname: "shed", Now: fixedNow})
	if err != nil {
		t.Fatal(err)
	}
	if repShed.Trashed != 1 {
		t.Fatalf("expected 1 trashed file, got %+v", repShed)
	}
	t.Setenv("CLOUDSYNC_STATE", laptopState)
	if _, err := SyncDrivePair(context.Background(), hub, laptopPair, DriveSyncOptions{Hostname: "laptop", Now: fixedNow}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(laptopRoot, "Docs", "handbook.md")); !os.IsNotExist(err) {
		t.Fatal("expected clean handbook.md to be removed on laptop after remote trash")
	}
}

func TestDriveDeleteVsRemoteEditKeepsNewerRemote(t *testing.T) {
	hub := newMockDriveHub()
	f := hub.seedFile("plan.txt", hub.rootID, []byte("v1"))
	dir := t.TempDir()
	t.Setenv("CLOUDSYNC_STATE", t.TempDir())
	pair := Pair{ID: "home", Local: dir, Engine: "drive"}

	if _, err := SyncDrivePair(context.Background(), hub, pair, DriveSyncOptions{Hostname: "laptop"}); err != nil {
		t.Fatal(err)
	}
	// Remote updates plan.txt, while laptop deletes it locally (simulate race where changes token hasn't seen it yet).
	if _, err := hub.UpdateFileContent(context.Background(), f.ID, bytes.NewReader([]byte("v2 from shed")), 12, time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	// Advance state's changeToken past the change so only GetFileMeta pre-check catches the race.
	st, _ := LoadDriveState("home")
	st.ChangeToken, _ = hub.GetStartPageToken(context.Background())
	_ = SaveDriveState("home", st)

	if err := os.Remove(filepath.Join(dir, "plan.txt")); err != nil {
		t.Fatal(err)
	}
	rep, err := SyncDrivePair(context.Background(), hub, pair, DriveSyncOptions{Hostname: "laptop"})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Trashed != 0 || rep.Downloaded != 1 {
		t.Fatalf("expected re-download instead of trashing newer remote, got %+v", rep)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "plan.txt"))
	if string(got) != "v2 from shed" {
		t.Fatalf("plan.txt = %q", string(got))
	}
}

func TestHTTPDriveClientOAuthRefreshAndResumableUpload(t *testing.T) {
	cfgDir := t.TempDir()
	t.Setenv("CLOUDSYNC_CONFIG", cfgDir)
	rcloneConf := filepath.Join(cfgDir, "rclone.conf")
	initial := `[gdrive-home]
type = drive
client_id = cid
client_secret = csec
token = {"access_token":"expired","token_type":"Bearer","refresh_token":"rtok","expiry":"2020-01-01T00:00:00Z"}
`
	if err := os.WriteFile(rcloneConf, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}

	var uploadedBytes []byte
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/token":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"fresh-token","token_type":"Bearer","expires_in":3600}`))
		case r.URL.Path == "/upload/files" && r.Method == http.MethodPost:
			if r.Header.Get("Authorization") != "Bearer fresh-token" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Location", srv.URL+"/upload-session/1")
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == "/upload-session/1" && r.Method == http.MethodPut:
			body, _ := io.ReadAll(r.Body)
			uploadedBytes = append(uploadedBytes, body...)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(DriveFile{
				ID:          "up-1",
				Name:        "hello.txt",
				MD5Checksum: md5Hex(uploadedBytes),
				Size:        int64(len(uploadedBytes)),
				Version:     1,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client, err := NewDriveClientForPair(Config{}, Pair{Remote: "gdrive-home"})
	if err != nil {
		t.Fatal(err)
	}
	client.apiBase = srv.URL
	client.uploadBase = srv.URL + "/upload"
	client.tokenURL = srv.URL + "/token"

	payload := []byte("hello drive v3 resumable")
	f, err := client.UploadNewFile(context.Background(), "hello.txt", "root", bytes.NewReader(payload), int64(len(payload)), time.Now(), nil)
	if err != nil {
		t.Fatalf("UploadNewFile failed: %v", err)
	}
	if f.ID != "up-1" || string(uploadedBytes) != string(payload) {
		t.Fatalf("unexpected upload result: %+v bytes=%q", f, string(uploadedBytes))
	}
	updatedConf, _ := os.ReadFile(rcloneConf)
	if !strings.Contains(string(updatedConf), `"access_token":"fresh-token"`) {
		t.Fatalf("expected refreshed token written back to rclone.conf, got:\n%s", string(updatedConf))
	}
}

func TestDriveStateSQLiteMigrationAndDelta(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("CLOUDSYNC_STATE", stateDir)

	// Seed a legacy JSON file and verify LoadDriveState transparently migrates it to drive.db.
	legacy := DriveState{
		Version:     1,
		RootID:      "root-123",
		ChangeToken: "tok-1",
		Items: map[string]*DriveItem{
			"f1": {ID: "f1", ParentID: "root-123", Name: "a.txt", RelPath: "a.txt", RemoteVersion: 1, LocalSize: 10, LocalInode: 42},
			"f2": {ID: "f2", ParentID: "root-123", Name: "b.txt", RelPath: "b.txt", RemoteVersion: 2, LocalSize: 20, LocalInode: 43},
		},
	}
	legacyPath := filepath.Join(stateDir, "drive-state-work.json")
	if err := WriteJSON(legacyPath, legacy); err != nil {
		t.Fatal(err)
	}

	st, err := LoadDriveState("work")
	if err != nil {
		t.Fatalf("LoadDriveState migrate: %v", err)
	}
	if st.RootID != "root-123" || st.ChangeToken != "tok-1" || len(st.Items) != 2 || st.Items["f1"].LocalInode != 42 {
		t.Fatalf("unexpected migrated state: %+v", st)
	}
	if _, err := os.Stat(legacyPath); !os.IsNotExist(err) {
		t.Fatal("expected legacy JSON file removed after SQLite migration")
	}
	if _, err := os.Stat(DriveDBFile()); err != nil {
		t.Fatalf("expected drive.db created: %v", err)
	}

	// Delta save: update f1, delete f2, add f3.
	st.ChangeToken = "tok-2"
	st.Items["f1"].RemoteVersion = 3
	delete(st.Items, "f2")
	st.Items["f3"] = &DriveItem{ID: "f3", ParentID: "root-123", Name: "c.txt", RelPath: "c.txt", RemoteVersion: 1, LocalSize: 30}
	if err := SaveDriveState("work", st); err != nil {
		t.Fatalf("SaveDriveState delta: %v", err)
	}
	RecordDriveEvent("work", "upload", "c.txt", "f3")

	reloaded, err := LoadDriveState("work")
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.ChangeToken != "tok-2" || len(reloaded.Items) != 2 || reloaded.Items["f1"].RemoteVersion != 3 || reloaded.Items["f3"].Name != "c.txt" || reloaded.Items["f2"] != nil {
		t.Fatalf("unexpected reloaded state: %+v", reloaded.Items)
	}

	if err := ResetDriveState("work"); err != nil {
		t.Fatal(err)
	}
	empty, err := LoadDriveState("work")
	if err != nil {
		t.Fatal(err)
	}
	if empty.ChangeToken != "" || len(empty.Items) != 0 {
		t.Fatalf("expected empty state after reset, got %+v", empty)
	}
}

func TestDriveParallelPoolAndSQLiteTotals(t *testing.T) {
	hub := newMockDriveHub()
	docs := hub.seedDir("Batch", "")
	for i := 0; i < 20; i++ {
		hub.seedFile(fmt.Sprintf("item-%02d.txt", i), docs.ID, []byte(fmt.Sprintf("payload-%02d", i)))
	}

	dir := t.TempDir()
	t.Setenv("CLOUDSYNC_STATE", t.TempDir())
	pair := Pair{ID: "work", Name: "Work", Local: dir, Engine: "drive"}

	// Concurrent initial download of 20 files across 6 workers.
	rep, err := SyncDrivePair(context.Background(), hub, pair, DriveSyncOptions{
		Hostname:    "laptop",
		Concurrency: 6,
	})
	if err != nil {
		t.Fatalf("parallel initial download: %v", err)
	}
	if rep.Downloaded != 20 || rep.Conflicts != 0 {
		t.Fatalf("expected 20 downloaded, got %+v", rep)
	}
	count, totalBytes, ok := DrivePairTotals("work")
	if !ok || count != 20 || totalBytes != 200 {
		t.Fatalf("DrivePairTotals = (%d, %d, %v), want (20, 200, true)", count, totalBytes, ok)
	}

	// Create 12 brand-new local files -> concurrent upload across 6 workers.
	for i := 0; i < 12; i++ {
		p := filepath.Join(dir, "Batch", fmt.Sprintf("new-%02d.txt", i))
		if err := os.WriteFile(p, []byte(fmt.Sprintf("uploaded-%02d", i)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rep, err = SyncDrivePair(context.Background(), hub, pair, DriveSyncOptions{
		Hostname:    "laptop",
		Concurrency: 6,
	})
	if err != nil {
		t.Fatalf("parallel incremental upload: %v", err)
	}
	if rep.Uploaded != 12 || rep.Conflicts != 0 {
		t.Fatalf("expected 12 uploaded, got %+v", rep)
	}
	count, _, ok = DrivePairTotals("work")
	if !ok || count != 32 {
		t.Fatalf("DrivePairTotals after upload = (%d, %v), want (32, true)", count, ok)
	}

	// RemoteOnly fast-path: local file added while RemoteOnly=true is NOT scanned when Drive has 0 changes.
	if err := os.WriteFile(filepath.Join(dir, "Batch", "unscanned.txt"), []byte("local only"), 0o644); err != nil {
		t.Fatal(err)
	}
	rep, err = SyncDrivePair(context.Background(), hub, pair, DriveSyncOptions{
		Hostname:   "laptop",
		RemoteOnly: true,
	})
	if err != nil {
		t.Fatalf("remote-only sync: %v", err)
	}
	if rep.Uploaded != 0 || rep.Downloaded != 0 {
		t.Fatalf("expected 0 local scan work during idle RemoteOnly sync, got %+v", rep)
	}
}

func TestDriveInotifyWatcher(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "Notes")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	dw, err := newDriveWatcher()
	if err != nil {
		t.Fatalf("newDriveWatcher: %v", err)
	}
	defer dw.Close()

	pair := Pair{ID: "home", Local: dir, Engine: "drive"}
	dw.SyncPairs([]Pair{pair})

	// Ignored temp file must not mark pair dirty.
	tmp := filepath.Join(sub, ".cloudsync-tmp-abc")
	if err := os.WriteFile(tmp, []byte("tmp"), 0o644); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if dirty := dw.TakeDirty(); dirty["home"] {
		t.Fatal("ignored temp file should not mark pair dirty")
	}

	// Real file write marks pair dirty and fires wakeCh after debounce.
	if err := os.WriteFile(filepath.Join(sub, "hello.md"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	select {
	case <-dw.WakeCh():
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for inotify wake")
	}
	dirty := dw.TakeDirty()
	if !dirty["home"] {
		t.Fatalf("expected home dirty after real write, got %+v", dirty)
	}
}

func TestDriveSyncSkipsGoogleBlockedFile(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("CLOUDSYNC_STATE", stateDir)
	hub := newMockDriveHub()
	hub.failDownload = map[string]error{}
	good := hub.seedFile("keep.txt", hub.rootID, []byte("keep me"))
	bad := hub.seedFile("blocked.zip", hub.rootID, []byte("nope"))
	hub.failDownload[bad.ID] = fmt.Errorf("download %s failed (403): cannotDownloadAbusiveFile", bad.ID)

	root := t.TempDir()
	pair := Pair{ID: "home", Name: "Home", Local: root, Engine: "drive"}
	report, err := SyncDrivePair(context.Background(), hub, pair, DriveSyncOptions{Hostname: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "keep.txt")); err != nil {
		t.Fatal("other files should still download")
	}
	if _, err := os.Stat(filepath.Join(root, "blocked.zip")); !os.IsNotExist(err) {
		t.Fatal("blocked file should not be downloaded")
	}
	if !blockedFile(pair.ID, "blocked.zip") {
		t.Fatal("blocked file should be remembered")
	}
	if report.Downloaded < 1 {
		t.Fatalf("expected the other file to download, got %+v", report)
	}
	_ = good

	hub.failDownload[bad.ID] = fmt.Errorf("download should not be retried")
	if _, err := SyncDrivePair(context.Background(), hub, pair, DriveSyncOptions{Hostname: "test"}); err != nil {
		t.Fatal(err)
	}
}
