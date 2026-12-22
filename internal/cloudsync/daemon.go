package cloudsync

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

var (
	stopCh        = make(chan struct{})
	currentMu     sync.Mutex
	currentProc   *exec.Cmd
	currentCancel context.CancelFunc
	currentPair   string
	currentDone   chan struct{}
	recentMu      sync.Mutex
	clientCacheMu sync.Mutex
	clientCache   = map[string]cachedDriveClient{}
)

type cachedDriveClient struct {
	key    string
	client *HTTPDriveClient
}

func cachedDriveClientForPair(cfg Config, pair Pair) (*HTTPDriveClient, error) {
	key := pair.Remote + "|" + cfg.ClientID + "|" + cfg.ClientSecret
	clientCacheMu.Lock()
	if entry, ok := clientCache[pair.ID]; ok && entry.key == key && entry.client != nil {
		clientCacheMu.Unlock()
		return entry.client, nil
	}
	clientCacheMu.Unlock()

	client, err := NewDriveClientForPair(cfg, pair)
	if err != nil {
		return nil, err
	}
	clientCacheMu.Lock()
	clientCache[pair.ID] = cachedDriveClient{key: key, client: client}
	clientCacheMu.Unlock()
	return client, nil
}

func logLine(message string) {
	_ = EnsureDir(StateDir())
	line := time.Now().Format("2006-01-02 15:04:05") + " " + message + "\n"
	f, err := os.OpenFile(LogFile(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	_, _ = f.WriteString(line)
	_ = f.Close()
}

func RecentNameFromLog(line string) string {
	text := strings.TrimSpace(line)
	if text == "" {
		return ""
	}
	if strings.HasPrefix(text, "{") {
		var payload struct {
			Msg    string `json:"msg"`
			Object string `json:"object"`
		}
		if json.Unmarshal([]byte(text), &payload) != nil {
			return ""
		}
		if payload.Object == "" {
			return ""
		}
		if !strings.Contains(payload.Msg, "Copied") && !strings.Contains(payload.Msg, "Updated") {
			return ""
		}
		return filepath.Base(payload.Object)
	}
	if !strings.Contains(text, "Copied") && !strings.Contains(text, "Updated") {
		return ""
	}
	name := text
	if idx := strings.LastIndex(text, ":"); idx >= 0 {
		name = strings.TrimSpace(text[idx+1:])
	}
	name = strings.Trim(name, `"'`)
	if name == "" || strings.Contains(name, `"`) {
		return ""
	}
	return filepath.Base(name)
}

func appendRecent(name, provider string) {
	recentMu.Lock()
	defer recentMu.Unlock()
	var recent []map[string]any
	_ = ReadJSON(RecentFile(), &recent)
	row := map[string]any{"name": name, "provider": provider, "at": Now()}
	recent = append([]map[string]any{row}, recent...)
	if len(recent) > 12 {
		recent = recent[:12]
	}
	_ = WriteJSON(RecentFile(), recent)
}

func updateTotals(cfg Config) {
	files := 0
	var nbytes int64
	for _, pair := range cfg.Pairs {
		if pair.Engine == "drive" {
			if count, size, ok := DrivePairTotals(pair.ID); ok {
				files += count
				nbytes += size
				continue
			}
		}
		count, size := WalkPairTotals(pair)
		files += count
		nbytes += size
	}
	_ = WriteJSON(TotalsFile(), map[string]any{"files": files, "bytes": nbytes, "at": Now()})
}

func Bootstrapped(pairID string) bool {
	boot := map[string]any{}
	if err := ReadJSON(BootstrapFile(), &boot); err != nil {
		return false
	}
	value, ok := boot[pairID]
	return ok && value != nil && value != false
}

func MarkBootstrapped(pairID string) error {
	boot := map[string]any{}
	_ = ReadJSON(BootstrapFile(), &boot)
	boot[pairID] = Now()
	return WriteJSON(BootstrapFile(), boot)
}

func CurrentPair() string {
	currentMu.Lock()
	defer currentMu.Unlock()
	return currentPair
}

func StopCurrent() {
	currentMu.Lock()
	proc := currentProc
	cancel := currentCancel
	done := currentDone
	currentMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if proc == nil || proc.Process == nil {
		if done != nil {
			select {
			case <-done:
			case <-time.After(8 * time.Second):
			}
		}
		return
	}
	_ = proc.Process.Signal(syscall.SIGTERM)
	if done == nil {
		deadline := time.Now().Add(8 * time.Second)
		for time.Now().Before(deadline) {
			if proc.Process.Signal(syscall.Signal(0)) != nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		_ = proc.Process.Kill()
		return
	}
	select {
	case <-done:
		return
	case <-time.After(8 * time.Second):
		_ = proc.Process.Kill()
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
	}
}

func runPair(cfg Config, pair Pair, filesOut *[]map[string]any, remoteOnly bool, watcher *driveWatcher) (string, bool) {
	if pair.Engine == "drive" {
		return runDrivePair(cfg, pair, filesOut, remoteOnly, watcher)
	}
	if len(pairFilterNames(pair)) > 0 {
		if err := WritePairFilters(pair); err != nil {
			return err.Error(), false
		}
	}
	for _, side := range SyncSides(pair) {
		if err := runSide(side, false, prepareSideResync(side, false), filesOut); err != "" {
			return err, false
		}
		if Paused() || PairPaused(pair.ID) {
			return "", false
		}
	}
	if _, err := RefreshShortcuts(pair); err != nil {
		logLine(fmt.Sprintf("docs refresh failed for %s: %v", pair.ID, err))
	}
	_ = ClearNeedsResync(pair.ID)
	_ = SaveFiltersHash(pair)
	return "", true
}

func runDrivePair(cfg Config, pair Pair, filesOut *[]map[string]any, remoteOnly bool, watcher *driveWatcher) (string, bool) {
	client, err := cachedDriveClientForPair(cfg, pair)
	if err != nil {
		return fmt.Sprintf("%s: %v", pair.ID, err), false
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	currentMu.Lock()
	currentCancel = cancel
	currentPair = pair.ID
	currentDone = done
	currentMu.Unlock()

	if watcher != nil {
		// Suppress self-generated inotify events while syncing this pair.
		watcher.Suppress(pair.ID, time.Now().Add(24*time.Hour))
	}

	watchDone := make(chan struct{})
	go watchPairStop(pair.ID, watchDone)

	report, syncErr := SyncDrivePair(ctx, client, pair, DriveSyncOptions{
		RemoteOnly: remoteOnly,
		OnActivity: func(files []map[string]any) {
			*filesOut = files
			_ = SaveStatus(CollectStatus(true, true, append([]map[string]any{}, files...), nil))
		},
		OnEvent: func(action, relPath string) {
			if action != "adopt" {
				logLine(fmt.Sprintf("drive[%s] %s %s", pair.ID, action, relPath))
				RecordDriveEvent(pair.ID, action, relPath, "")
			}
		},
		CheckStop: func() bool {
			return stopping() || Paused() || PairPaused(pair.ID)
		},
	})

	if watcher != nil {
		// Short grace window after sync finishes so kernel-queued events from our own writes don't re-trigger.
		watcher.Suppress(pair.ID, time.Now().Add(500*time.Millisecond))
	}

	close(watchDone)
	cancel()
	close(done)
	currentMu.Lock()
	currentCancel = nil
	currentPair = ""
	currentDone = nil
	currentMu.Unlock()
	*filesOut = nil

	if stopping() || Paused() || PairPaused(pair.ID) {
		return "", false
	}
	if syncErr != nil {
		return fmt.Sprintf("%s: %v", pair.ID, syncErr), false
	}
	changed := report.Adopted+report.Downloaded+report.Uploaded+report.Moved+report.Trashed+report.Conflicts > 0
	if changed {
		logLine(fmt.Sprintf("drive[%s] done: adopted=%d down=%d up=%d moved=%d trashed=%d conflicts=%d",
			pair.ID, report.Adopted, report.Downloaded, report.Uploaded, report.Moved, report.Trashed, report.Conflicts))
	}
	_ = ClearNeedsResync(pair.ID)
	return "", changed
}

func runSide(side SyncSide, dryRun, resync bool, filesOut *[]map[string]any) string {
	for attempt := 0; attempt < 32; attempt++ {
		errMsg, retry := runSideOnce(side, dryRun, resync, filesOut)
		if !retry {
			return errMsg
		}
		resync = true
	}
	return side.Pair.ID + ": too many Google-blocked files in one sync"
}

func runSideOnce(side SyncSide, dryRun, resync bool, filesOut *[]map[string]any) (string, bool) {
	if bisyncRunning() {
		return "a CloudSync bisync is already running", false
	}
	if err := EnsureSideCheckFiles(side, true); err != nil {
		return err.Error(), false
	}
	cmd := rcloneCmd(BisyncSideArgs(side, dryRun, resync)...)
	logFile, logErr := os.OpenFile(TransferLogFile(), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if logErr == nil {
		defer logFile.Close()
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err.Error(), false
	}
	cmd.Stdout = os.Stdout
	if err := cmd.Start(); err != nil {
		return err.Error(), false
	}
	done := make(chan struct{})
	currentMu.Lock()
	currentProc = cmd
	currentPair = side.Pair.ID
	currentDone = done
	currentMu.Unlock()

	watchDone := make(chan struct{})
	go watchPairStop(side.Pair.ID, watchDone)

	errors := []string{}
	reader := bufio.NewReaderSize(stderr, 64*1024)
	for {
		raw, readErr := reader.ReadString('\n')
		if raw == "" && readErr != nil {
			break
		}
		line := strings.TrimRight(raw, "\r\n")
		if logErr == nil {
			_, _ = logFile.WriteString(line + "\n")
		}
		if stats := ParseStatsLine(line); stats != nil {
			logText := ""
			if logErr == nil {
				_ = logFile.Sync()
				logText = tailFile(TransferLogFile(), 256*1024)
			}
			*filesOut = ActivitySideFiles(stats, logText, side.Pair, side.Local)
			_ = SaveStatus(CollectStatus(true, true, append([]map[string]any{}, *filesOut...), nil))
			continue
		}
		text := strings.TrimSpace(line)
		if text == "" {
			continue
		}
		if !strings.Contains(text, `"level":"debug"`) {
			logLine(text)
		}
		if strings.Contains(text, `"level":"error"`) || strings.HasPrefix(strings.ToLower(text), "error") {
			if len(text) > 240 {
				text = text[:240]
			}
			errors = append(errors, text)
		}
		if name := RecentNameFromLog(text); name != "" {
			appendRecent(name, firstNonEmpty(side.Pair.Provider, "Google Drive"))
		}
		if readErr != nil {
			break
		}
	}
	code := 0
	if err := cmd.Wait(); err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			code = exit.ExitCode()
		} else {
			code = 1
		}
	}
	close(watchDone)
	close(done)
	currentMu.Lock()
	currentProc = nil
	currentPair = ""
	currentDone = nil
	currentMu.Unlock()
	*filesOut = nil
	if Paused() || PairPaused(side.Pair.ID) {
		return "", false
	}
	if code == 0 {
		if side.Folder != "" {
			_ = MarkFolderSynced(side.Pair.ID, side.Folder)
		}
		return "", false
	}
	if !dryRun && logErr == nil {
		_ = logFile.Sync()
		if rememberAbusiveFromLog(side, tailFile(TransferLogFile(), 2*1024*1024)) > 0 {
			return "", true
		}
	}
	label := side.Pair.ID
	if side.Folder != "" {
		label += "/" + side.Folder
	}
	if code == 7 {
		MarkSideNeedsResync(side)
		return label + ": bisync needs a bootstrap resync", false
	}
	if len(errors) > 0 {
		return errors[len(errors)-1], false
	}
	return fmt.Sprintf("%s: rclone bisync exited %d", label, code), false
}

func Loop() error {
	if err := EnsureDir(StateDir()); err != nil {
		return err
	}
	if err := os.WriteFile(PIDFile(), []byte(fmt.Sprintf("%d\n", os.Getpid())), 0o600); err != nil {
		return err
	}
	cfg, err := EnsureConfig()
	if err != nil {
		return err
	}
	_ = SaveStatus(CollectStatus(true, false, nil, nil))

	sig := make(chan os.Signal, 2)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		<-sig
		select {
		case <-stopCh:
		default:
			close(stopCh)
		}
		StopCurrent()
	}()

	watcher, watchErr := newDriveWatcher()
	if watchErr != nil {
		logLine(fmt.Sprintf("inotify watcher unavailable (falling back to polling): %v", watchErr))
	} else {
		defer watcher.Close()
	}

	const (
		driveRemotePollInterval = 30 * time.Second
		driveFullScanInterval   = 30 * time.Minute
	)
	lastTotals := time.Time{}
	lastFullScan := map[string]time.Time{}
	for {
		select {
		case <-stopCh:
			_ = SaveStatus(CollectStatus(false, false, nil, nil))
			_ = os.Remove(PIDFile())
			return nil
		default:
		}

		cfg, err = EnsureConfig()
		if err != nil {
			_ = SaveStatus(EmptyStatus(err.Error()))
			if waitOrStop(5 * time.Second) {
				continue
			}
			_ = os.Remove(PIDFile())
			return nil
		}
		if watcher != nil {
			watcher.SyncPairs(cfg.Pairs)
		}
		errors := []string{}
		files := []map[string]any{}
		if Paused() {
			_ = SaveStatus(CollectStatus(true, false, nil, nil))
			if waitOrStop(2 * time.Second) {
				continue
			}
			_ = SaveStatus(CollectStatus(false, false, nil, nil))
			_ = os.Remove(PIDFile())
			return nil
		}

		var dirtyPairs map[string]bool
		if watcher != nil {
			dirtyPairs = watcher.TakeDirty()
		}
		anyChanged := false
		allDrive := len(cfg.Pairs) > 0

		for _, pair := range cfg.Pairs {
			if pair.Engine != "drive" {
				allDrive = false
			}
			if stopping() || Paused() {
				break
			}
			if !RemoteReady(pair) {
				errors = append(errors, firstNonEmpty(pair.Email, pair.ID)+": Google Drive is not signed in")
				continue
			}
			if pair.Engine != "drive" && !Bootstrapped(pair.ID) {
				errors = append(errors, pair.ID+": run cloudsync bootstrap before live sync")
				continue
			}
			if PairPaused(pair.ID) {
				continue
			}
			if st, err := os.Stat(pair.Local); err != nil || !st.IsDir() {
				errors = append(errors, pair.Local+" is not mounted")
				continue
			}

			// If inotify is active and this Drive pair hasn't had local changes and was full-scanned
			// recently, do a fast Drive-only changes check with zero local disk wakeups!
			remoteOnly := false
			if pair.Engine == "drive" && watcher != nil {
				needsFull := dirtyPairs[pair.ID] || time.Since(lastFullScan[pair.ID]) >= driveFullScanInterval
				remoteOnly = !needsFull
			}

			if !remoteOnly {
				_ = SaveStatus(CollectStatus(true, true, files, errors))
			}
			errMsg, changed := runPair(cfg, pair, &files, remoteOnly, watcher)
			if errMsg != "" {
				errors = append(errors, errMsg)
				logLine(errMsg)
			} else if !remoteOnly && pair.Engine == "drive" {
				lastFullScan[pair.ID] = time.Now()
			}
			if changed {
				anyChanged = true
			}
		}

		if anyChanged || time.Since(lastTotals) > 10*time.Minute {
			updateTotals(cfg)
			lastTotals = time.Now()
		}
		_ = SaveStatus(CollectStatus(true, false, nil, errors))

		waitDur := time.Duration(cfg.IntervalSec) * time.Second
		if allDrive {
			waitDur = driveRemotePollInterval
		} else if waitDur < 30*time.Second {
			waitDur = 30 * time.Second
		}
		if !waitOrWake(waitDur, watcher) {
			_ = SaveStatus(CollectStatus(false, false, nil, nil))
			_ = os.Remove(PIDFile())
			return nil
		}
	}
}

func waitOrWake(d time.Duration, watcher *driveWatcher) bool {
	if watcher == nil {
		return waitOrStop(d)
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-stopCh:
		return false
	case <-watcher.WakeCh():
		return true
	case <-timer.C:
		return true
	}
}

func watchPairStop(pairID string, watchDone <-chan struct{}) {
	ticker := time.NewTicker(400 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-watchDone:
			return
		case <-stopCh:
			StopCurrent()
			return
		case <-ticker.C:
			if Paused() || PairPaused(pairID) {
				StopCurrent()
				return
			}
		}
	}
}

func waitOrStop(d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-stopCh:
		return false
	case <-timer.C:
		return true
	}
}

func stopping() bool {
	select {
	case <-stopCh:
		return true
	default:
		return false
	}
}

func DaemonRunning() bool {
	raw, err := os.ReadFile(PIDFile())
	if err != nil {
		return false
	}
	var pid int
	if _, err := fmt.Sscanf(strings.TrimSpace(string(raw)), "%d", &pid); err != nil || pid <= 0 {
		return false
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	if proc.Signal(syscall.Signal(0)) != nil {
		return false
	}
	rawCmd, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
	if err != nil {
		return false
	}
	cmdline := strings.ReplaceAll(string(rawCmd), "\x00", " ")
	return strings.Contains(cmdline, "cloudsync") && strings.Contains(cmdline, "daemon")
}
