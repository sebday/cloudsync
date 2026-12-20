package cloudsync

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

type RcloneError struct {
	Message string
}

func (e RcloneError) Error() string {
	return e.Message
}

func rcloneCmd(args ...string) *exec.Cmd {
	cmd := exec.Command(WhichRclone(), append([]string{"--config", RcloneConfigFile()}, args...)...)
	return cmd
}

func runRclone(timeout time.Duration, args ...string) (string, string, int, error) {
	cmd := rcloneCmd(args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if timeout > 0 {
		timer := time.AfterFunc(timeout, func() {
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
		})
		defer timer.Stop()
	}
	err := cmd.Run()
	code := 0
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			code = exit.ExitCode()
		} else {
			return stdout.String(), stderr.String(), 1, RcloneError{Message: err.Error()}
		}
	}
	return stdout.String(), stderr.String(), code, nil
}

func RcloneAvailable() bool {
	_, _, code, err := runRclone(8*time.Second, "version")
	return err == nil && code == 0
}

func ListRemotes() []string {
	stdout, _, code, err := runRclone(10*time.Second, "listremotes")
	if err != nil || code != 0 {
		return nil
	}
	var names []string
	for _, line := range strings.Split(stdout, "\n") {
		name := strings.TrimSuffix(strings.TrimSpace(line), ":")
		if name != "" {
			names = append(names, name)
		}
	}
	return names
}

func RemoteReady(pair Pair) bool {
	for _, name := range ListRemotes() {
		if name == pair.Remote {
			return true
		}
	}
	return false
}

type SyncSide struct {
	Pair   Pair
	Folder string
	Local  string
	Remote string
}

func SyncSides(pair Pair) []SyncSide {
	sides := []SyncSide{{
		Pair:   pair,
		Local:  pair.Local,
		Remote: RemoteSpec(pair),
	}}
	for _, folder := range relocatedFolders(pair) {
		if excluded(pair, folder) {
			continue
		}
		sides = append(sides, SyncSide{
			Pair:   pair,
			Folder: folder,
			Local:  FolderLocal(pair, folder),
			Remote: FolderRemoteSpec(pair, folder),
		})
	}
	return sides
}

func sideFilters(side SyncSide) string {
	if side.Folder == "" {
		return FiltersFor(side.Pair)
	}
	return FiltersFile()
}

func sideNeedsResync(side SyncSide, force bool) bool {
	if force || side.Pair.NeedsResync && side.Folder == "" {
		return true
	}
	if side.Folder == "" {
		return FiltersChanged(side.Pair)
	}
	return !FolderSynced(side.Pair.ID, side.Folder)
}

func BisyncArgs(pair Pair, dryRun, resync bool) []string {
	return BisyncSideArgs(SyncSide{Pair: pair, Local: pair.Local, Remote: RemoteSpec(pair)}, dryRun, resync)
}

func BisyncSideArgs(side SyncSide, dryRun, resync bool) []string {
	args := []string{
		"bisync",
		side.Local,
		side.Remote,
		"--filters-file", sideFilters(side),
		"--create-empty-src-dirs",
		"--resilient",
		"--recover",
		"--max-lock", "2m",
		"--conflict-resolve", "none",
		"--conflict-loser", "num",
		"--max-delete", "25",
		"--drive-skip-gdocs",
		"--drive-skip-dangling-shortcuts",
		"--check-access",
		"--check-filename", "RCLONE_TEST",
		"--stats", "1s",
		"--stats-one-line",
		"--use-json-log",
		"-v",
	}
	if dryRun {
		args = append(args, "--dry-run")
	}
	if resync {
		args = append(args, "--resync", "--resync-mode", "newer")
	}
	return args
}

func EnsureCheckFiles(pair Pair, upload bool) error {
	return EnsureSideCheckFiles(SyncSide{Pair: pair, Local: pair.Local, Remote: RemoteSpec(pair)}, upload)
}

func EnsureSideCheckFiles(side SyncSide, upload bool) error {
	st, err := os.Stat(side.Local)
	if err != nil || !st.IsDir() {
		return fmt.Errorf("%s is not mounted", side.Local)
	}
	marker := filepath.Join(side.Local, "RCLONE_TEST")
	if _, err := os.Stat(marker); os.IsNotExist(err) {
		if err := os.WriteFile(marker, []byte("cloudsync\n"), 0o644); err != nil {
			return err
		}
	}
	stdout, _, code, err := runRclone(30*time.Second, "lsf", side.Remote, "--include", "RCLONE_TEST")
	if err == nil && code == 0 && strings.Contains(stdout, "RCLONE_TEST") {
		return nil
	}
	if !upload {
		return nil
	}
	tmp := filepath.Join(side.Local, ".cloudsync-rclone-test")
	if err := os.WriteFile(tmp, []byte("cloudsync\n"), 0o644); err != nil {
		return err
	}
	defer os.Remove(tmp)
	remote := side.Remote
	dest := strings.TrimSuffix(remote, ":") + ":RCLONE_TEST"
	if !strings.HasSuffix(remote, ":") {
		dest = strings.TrimSuffix(remote, "/") + "/RCLONE_TEST"
	}
	_, stderr, code, err := runRclone(60*time.Second, "copyto", tmp, dest)
	if err != nil {
		return err
	}
	if code != 0 {
		msg := strings.TrimSpace(stderr)
		if msg == "" {
			msg = "could not create RCLONE_TEST"
		}
		return RcloneError{Message: lastLine(msg)}
	}
	return nil
}

func remoteAuthorized(name string) bool {
	_, _, code, err := runRclone(30*time.Second, "about", name+":")
	return err == nil && code == 0
}

func CreateDriveRemote(name, clientID, clientSecret string) error {
	exists := false
	for _, remote := range ListRemotes() {
		if remote == name {
			exists = true
			break
		}
	}
	args := []string{"config"}
	if exists {
		args = append(args, "update", name)
	} else {
		args = append(args, "create", name, "drive")
	}
	args = append(args, "scope", "drive", "config_is_local", "true")
	if exists {
		args = append(args, "config_refresh_token", "false")
	}
	cmd := rcloneCmd(args...)
	cmd.Stdin = nil
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = os.Environ()
	if clientID != "" {
		cmd.Env = append(cmd.Env, "RCLONE_DRIVE_CLIENT_ID="+clientID)
	}
	if clientSecret != "" {
		cmd.Env = append(cmd.Env, "RCLONE_DRIVE_CLIENT_SECRET="+clientSecret)
	}
	err := cmd.Run()
	if err != nil && !remoteAuthorized(name) {
		return RcloneError{Message: "Google Drive sign-in failed"}
	}
	if err := saveRemoteClient(name, clientID, clientSecret); err != nil && remoteAuthorized(name) {
		return err
	}
	if exists && !remoteAuthorized(name) {
		reconnect := rcloneCmd("config", "reconnect", name+":")
		reconnect.Stdout = os.Stdout
		reconnect.Stderr = os.Stderr
		reconnect.Env = cmd.Env
		if err := reconnect.Run(); err != nil && !remoteAuthorized(name) {
			return RcloneError{Message: "Google Drive sign-in failed"}
		}
		if err := saveRemoteClient(name, clientID, clientSecret); err != nil {
			return err
		}
	}
	return nil
}

func ParseStatsLine(line string) map[string]any {
	text := strings.TrimSpace(line)
	if !strings.HasPrefix(text, "{") {
		return nil
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		return nil
	}
	stats, _ := payload["stats"].(map[string]any)
	return stats
}

func TransferringFiles(stats map[string]any, pair Pair) []map[string]any {
	return TransferringSideFiles(stats, pair, pair.Local)
}

func TransferringSideFiles(stats map[string]any, pair Pair, local string) []map[string]any {
	rows, _ := stats["transferring"].([]any)
	out := make([]map[string]any, 0)
	for _, row := range rows {
		item, ok := row.(map[string]any)
		if !ok {
			continue
		}
		name, _ := item["name"].(string)
		if name == "" {
			continue
		}
		path := name
		if !strings.HasPrefix(name, "/") {
			path = filepath.Join(local, name)
		}
		done := int64(intFrom(item["bytes"]))
		total := int64(intFrom(item["size"]))
		percent := int(floatFrom(item["percentage"]))
		detail := fmt.Sprintf("%d%%", percent)
		if total > 0 {
			detail = fmt.Sprintf("%d%% · %s of %s", percent, formatByteSize(done), formatByteSize(total))
		}
		out = append(out, map[string]any{
			"path":    path,
			"name":    filepath.Base(name),
			"action":  "syncing",
			"done":    done,
			"total":   total,
			"percent": percent,
			"detail":  detail,
			"pair":    pair.ID,
		})
	}
	return out
}

func WalkLocalTotals(local string, exclude []string) (int, int64) {
	skipExt := map[string]bool{
		".gdoc": true, ".gsheet": true, ".gslides": true, ".gdraw": true, ".gform": true, ".gdsheet": true,
		".gddoc": true, ".gdslides": true, ".gdlink": true, ".gdform": true, ".gmap": true, ".gsite": true,
	}
	pair := Pair{Local: local, Exclude: exclude}
	files := 0
	var nbytes int64
	_ = filepath.WalkDir(local, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".Trash-1000" || strings.HasPrefix(name, ".Trash-") || name == ".insync" {
				return filepath.SkipDir
			}
			if path != local && filepath.Dir(path) == local && skippedRoot(pair, name) {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Name() == "RCLONE_TEST" || d.Name() == ".DS_Store" || strings.HasPrefix(d.Name(), "~$") {
			return nil
		}
		if skipExt[strings.ToLower(filepath.Ext(d.Name()))] {
			return nil
		}
		info, err := d.Info()
		if err != nil || !info.Mode().IsRegular() {
			return nil
		}
		files++
		nbytes += info.Size()
		return nil
	})
	return files, nbytes
}

func WalkPairTotals(pair Pair) (int, int64) {
	files, nbytes := WalkLocalTotals(pair.Local, pairFilterNames(pair))
	for _, folder := range relocatedFolders(pair) {
		if excluded(pair, folder) {
			continue
		}
		count, size := WalkLocalTotals(FolderLocal(pair, folder), nil)
		files += count
		nbytes += size
	}
	return files, nbytes
}

func saveRemoteClient(remote, clientID, clientSecret string) error {
	if clientID == "" && clientSecret == "" {
		return nil
	}
	values := map[string]string{}
	if clientID != "" {
		values["client_id"] = clientID
	}
	if clientSecret != "" {
		values["client_secret"] = clientSecret
	}
	return setRcloneRemoteKeys(remote, values)
}

func setRcloneRemoteKeys(remote string, values map[string]string) error {
	path := RcloneConfigFile()
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := strings.Split(string(raw), "\n")
	section := ""
	seen := map[string]bool{}
	found := false
	out := make([]string, 0, len(lines)+len(values))
	flushMissing := func() {
		if section != remote {
			return
		}
		for key, value := range values {
			if !seen[key] {
				out = append(out, key+" = "+value)
				seen[key] = true
			}
		}
	}
	for _, line := range lines {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "[") && strings.HasSuffix(trim, "]") {
			flushMissing()
			section = strings.TrimSuffix(strings.TrimPrefix(trim, "["), "]")
			seen = map[string]bool{}
			if section == remote {
				found = true
			}
			out = append(out, line)
			continue
		}
		if section == remote {
			key := strings.TrimSpace(strings.SplitN(trim, "=", 2)[0])
			if _, ok := values[key]; ok && strings.Contains(trim, "=") {
				out = append(out, key+" = "+values[key])
				seen[key] = true
				continue
			}
		}
		out = append(out, line)
	}
	flushMissing()
	if !found {
		return fmt.Errorf("rclone remote %s is missing", remote)
	}
	text := strings.Join(out, "\n")
	if !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		return err
	}
	return os.Chmod(path, 0o600)
}

func lastLine(text string) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	if len(lines) == 0 {
		return text
	}
	return lines[len(lines)-1]
}

func intFrom(value any) int {
	switch n := value.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case json.Number:
		i, _ := n.Int64()
		return int(i)
	default:
		return 0
	}
}

func floatFrom(value any) float64 {
	switch n := value.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	default:
		return 0
	}
}

func stringFrom(value any) string {
	if value == nil {
		return ""
	}
	if s, ok := value.(string); ok {
		return s
	}
	return fmt.Sprint(value)
}
