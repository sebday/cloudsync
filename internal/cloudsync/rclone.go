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

func BisyncArgs(pair Pair, dryRun, resync bool) []string {
	args := []string{
		"bisync",
		pair.Local,
		RemoteSpec(pair),
		"--filters-file", FiltersFor(pair),
		"--create-empty-src-dirs",
		"--resilient",
		"--recover",
		"--max-lock", "2m",
		"--conflict-resolve", "none",
		"--conflict-loser", "num",
		"--max-delete", "25",
		"--drive-skip-gdocs",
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

func EnsureCheckFiles(pair Pair) error {
	if err := os.MkdirAll(pair.Local, 0o755); err != nil {
		return err
	}
	marker := filepath.Join(pair.Local, "RCLONE_TEST")
	if _, err := os.Stat(marker); os.IsNotExist(err) {
		if err := os.WriteFile(marker, []byte("cloudsync\n"), 0o644); err != nil {
			return err
		}
	}
	stdout, _, code, err := runRclone(30*time.Second, "lsf", RemoteSpec(pair), "--include", "RCLONE_TEST")
	if err == nil && code == 0 && strings.Contains(stdout, "RCLONE_TEST") {
		return nil
	}
	tmp := filepath.Join(pair.Local, ".cloudsync-rclone-test")
	if err := os.WriteFile(tmp, []byte("cloudsync\n"), 0o644); err != nil {
		return err
	}
	defer os.Remove(tmp)
	remote := RemoteSpec(pair)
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
	if clientID != "" {
		args = append(args, "client_id", clientID)
	}
	if clientSecret != "" {
		args = append(args, "client_secret", clientSecret)
	}
	cmd := rcloneCmd(args...)
	cmd.Stdin = nil
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	err := cmd.Run()
	if err != nil && !remoteAuthorized(name) {
		return RcloneError{Message: "Google Drive sign-in failed"}
	}
	if exists && !remoteAuthorized(name) {
		reconnect := rcloneCmd("config", "reconnect", name+":")
		reconnect.Stdout = os.Stdout
		reconnect.Stderr = os.Stderr
		if err := reconnect.Run(); err != nil && !remoteAuthorized(name) {
			return RcloneError{Message: "Google Drive sign-in failed"}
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
			path = filepath.Join(pair.Local, name)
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

func WalkLocalTotals(local string) (int, int64) {
	skipExt := map[string]bool{
		".gdoc": true, ".gsheet": true, ".gslides": true, ".gdraw": true, ".gform": true, ".gdsheet": true,
	}
	files := 0
	var nbytes int64
	_ = filepath.WalkDir(local, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".Trash-1000" || name == ".insync" {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Name() == "RCLONE_TEST" {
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
