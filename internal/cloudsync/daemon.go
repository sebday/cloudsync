package cloudsync

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

var (
	stopCh      = make(chan struct{})
	currentMu   sync.Mutex
	currentProc *exec.Cmd
	currentPair string
)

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

func appendRecent(name, provider string) {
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
		count, size := WalkLocalTotals(pair.Local)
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
	currentMu.Unlock()
	if proc == nil || proc.Process == nil {
		return
	}
	_ = proc.Process.Signal(syscall.SIGTERM)
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if proc.ProcessState != nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	_ = proc.Process.Kill()
}

func runPair(pair Pair, filesOut *[]map[string]any) string {
	if err := EnsureCheckFiles(pair); err != nil {
		return err.Error()
	}
	if len(pair.Exclude) > 0 {
		if err := WritePairFilters(pair); err != nil {
			return err.Error()
		}
	}
	cmd := rcloneCmd(BisyncArgs(pair, false, pair.NeedsResync)...)
	logFile, logErr := os.OpenFile(TransferLogFile(), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if logErr == nil {
		defer logFile.Close()
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err.Error()
	}
	cmd.Stdout = os.Stdout
	if err := cmd.Start(); err != nil {
		return err.Error()
	}
	currentMu.Lock()
	currentProc = cmd
	currentPair = pair.ID
	currentMu.Unlock()

	errors := []string{}
	scanner := bufio.NewScanner(stderr)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if logErr == nil {
			_, _ = logFile.WriteString(line + "\n")
		}
		if stats := ParseStatsLine(line); stats != nil {
			*filesOut = TransferringFiles(stats, pair)
			_ = SaveStatus(CollectStatus(true, true, append([]map[string]any{}, *filesOut...), nil))
			continue
		}
		text := strings.TrimSpace(line)
		if text == "" {
			continue
		}
		logLine(text)
		if strings.Contains(text, `"level":"error"`) || strings.HasPrefix(strings.ToLower(text), "error") {
			if len(text) > 240 {
				text = text[:240]
			}
			errors = append(errors, text)
		}
		if strings.Contains(text, "Copied") || strings.Contains(text, "Updated") {
			name := text
			if idx := strings.LastIndex(text, ":"); idx >= 0 {
				name = strings.TrimSpace(text[idx+1:])
			}
			if name != "" {
				appendRecent(filepath.Base(name), firstNonEmpty(pair.Provider, "Google Drive"))
			}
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
	currentMu.Lock()
	currentProc = nil
	currentPair = ""
	currentMu.Unlock()
	*filesOut = nil
	if Paused() {
		return ""
	}
	if code == 0 {
		if _, err := RefreshShortcuts(pair); err != nil {
			logLine(fmt.Sprintf("docs refresh failed for %s: %v", pair.ID, err))
		}
		_ = ClearNeedsResync(pair.ID)
		return ""
	}
	if code == 7 {
		return pair.ID + ": bisync needs a bootstrap resync"
	}
	if len(errors) > 0 {
		return errors[len(errors)-1]
	}
	return fmt.Sprintf("%s: rclone bisync exited %d", pair.ID, code)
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

	lastTotals := time.Time{}
	for {
		select {
		case <-stopCh:
			_ = SaveStatus(CollectStatus(false, false, nil, nil))
			_ = os.Remove(PIDFile())
			return nil
		default:
		}

		cfg, _ = EnsureConfig()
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
		if InsyncRunning() {
			_ = SaveStatus(CollectStatus(true, false, nil, []string{"Insync is still running. Stop it before CloudSync writes to Drive."}))
			if waitOrStop(5 * time.Second) {
				continue
			}
			_ = SaveStatus(CollectStatus(false, false, nil, nil))
			_ = os.Remove(PIDFile())
			return nil
		}

		for _, pair := range cfg.Pairs {
			if stopping() || Paused() {
				break
			}
			if !RemoteReady(pair) {
				errors = append(errors, firstNonEmpty(pair.Email, pair.ID)+": Google Drive is not signed in")
				continue
			}
			if !Bootstrapped(pair.ID) {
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
			_ = SaveStatus(CollectStatus(true, true, files, errors))
			if err := runPair(pair, &files); err != "" {
				errors = append(errors, err)
				logLine(err)
			}
		}

		if time.Since(lastTotals) > 10*time.Minute {
			updateTotals(cfg)
			lastTotals = time.Now()
		}
		_ = SaveStatus(CollectStatus(true, false, nil, errors))
		interval := cfg.IntervalSec
		if interval < 30 {
			interval = 30
		}
		if !waitOrStop(time.Duration(interval) * time.Second) {
			_ = SaveStatus(CollectStatus(false, false, nil, nil))
			_ = os.Remove(PIDFile())
			return nil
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
	return proc.Signal(syscall.Signal(0)) == nil
}
