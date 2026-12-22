package cloudsync

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func Main(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: cloudsync status|daemon|start|stop|pause|resume|add|remove|connect|set-client|set-engine|folders|set-folder|set-root|dry-run|bootstrap|sync|open")
		return 1
	}
	var err error
	code := 0
	switch args[0] {
	case "status":
		code, err = cmdStatus()
	case "daemon":
		code, err = cmdDaemon()
	case "start":
		code, err = cmdStart()
	case "stop":
		code, err = cmdStop()
	case "pause":
		pair := ""
		if len(args) > 1 {
			pair = args[1]
		}
		code, err = cmdPause(pair)
	case "resume":
		pair := ""
		if len(args) > 1 {
			pair = args[1]
		}
		code, err = cmdResume(pair)
	case "add":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "usage: cloudsync add <name> [local-folder]")
			return 1
		}
		local := ""
		if len(args) > 2 {
			local = args[2]
		}
		code, err = cmdAdd(args[1], local)
	case "remove":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "usage: cloudsync remove <pair>")
			return 1
		}
		code, err = cmdRemove(args[1])
	case "connect":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "usage: cloudsync connect <pair>")
			return 1
		}
		code, err = cmdConnect(args[1])
	case "set-client":
		if len(args) < 3 {
			fmt.Fprintln(os.Stderr, "usage: cloudsync set-client <client_id> <client_secret>")
			return 1
		}
		code, err = cmdSetClient(args[1], args[2])
	case "set-engine":
		if len(args) < 3 {
			fmt.Fprintln(os.Stderr, "usage: cloudsync set-engine <pair> drive|bisync")
			return 1
		}
		code, err = cmdSetEngine(args[1], args[2])
	case "dry-run":
		pair := ""
		if len(args) > 1 {
			pair = args[1]
		}
		code, err = cmdDryRun(pair)
	case "bootstrap":
		pair := ""
		if len(args) > 1 {
			pair = args[1]
		}
		code, err = cmdBootstrap(pair)
	case "sync":
		pair := ""
		if len(args) > 1 {
			pair = args[1]
		}
		code, err = cmdSync(pair)
	case "folders":
		pair := ""
		if len(args) > 1 {
			pair = args[1]
		}
		code, err = cmdFolders(pair)
	case "set-folder":
		if len(args) < 4 {
			fmt.Fprintln(os.Stderr, "usage: cloudsync set-folder <pair> <folder> include|exclude|path [dir]")
			return 1
		}
		dest := ""
		if len(args) > 4 {
			dest = args[4]
		}
		code, err = cmdSetFolder(args[1], args[2], args[3], dest)
	case "set-root":
		if len(args) < 3 {
			fmt.Fprintln(os.Stderr, "usage: cloudsync set-root <pair> <dir>")
			return 1
		}
		code, err = cmdSetRoot(args[1], args[2])
	case "open":
		pair := ""
		if len(args) > 1 {
			pair = args[1]
		}
		code, err = cmdOpen(pair)
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n", args[0])
		return 1
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		return 1
	}
	return code
}

func cmdStatus() (int, error) {
	payload := LoadStatus()
	if !DaemonRunning() {
		payload = CollectStatus(false, false, nil, nil)
	}
	payload.Daemon = DaemonRunning()
	payload = EnrichStatus(payload)
	data, err := json.Marshal(payload)
	if err != nil {
		return 1, err
	}
	fmt.Println(string(data))
	return 0, nil
}

func cmdDaemon() (int, error) {
	if DaemonRunning() {
		return 1, fmt.Errorf("cloudsync daemon already running")
	}
	return 0, Loop()
}

func cmdStart() (int, error) {
	if _, err := EnsureConfig(); err != nil {
		return 1, err
	}
	if DaemonRunning() {
		fmt.Println("already running")
		return 0, nil
	}
	unit := filepath.Join(homeDir(), ".config", "systemd", "user", "cloudsync.service")
	if _, err := os.Stat(unit); err == nil {
		_ = exec.Command("systemctl", "--user", "start", "cloudsync.service").Run()
		time.Sleep(400 * time.Millisecond)
		if DaemonRunning() {
			fmt.Println("started")
			return 0, nil
		}
	}
	if err := EnsureDir(StateDir()); err != nil {
		return 1, err
	}
	log, err := os.OpenFile(filepath.Join(StateDir(), "daemon.out"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return 1, err
	}
	exe, err := os.Executable()
	if err != nil {
		return 1, err
	}
	cmd := exec.Command(exe, "daemon")
	cmd.Stdout = log
	cmd.Stderr = log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return 1, err
	}
	_ = os.WriteFile(PIDFile(), []byte(strconv.Itoa(cmd.Process.Pid)+"\n"), 0o600)
	fmt.Println("started")
	return 0, nil
}

func cmdStop() (int, error) {
	_ = exec.Command("systemctl", "--user", "stop", "cloudsync.service").Run()
	if DaemonRunning() {
		raw, err := os.ReadFile(PIDFile())
		if err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil {
				_ = syscall.Kill(pid, syscall.SIGTERM)
			}
		}
	}
	fmt.Println("stopped")
	return 0, nil
}

func cmdPause(pairID string) (int, error) {
	if pairID == "" {
		if err := SetPaused(true); err != nil {
			return 1, err
		}
		_ = SaveStatus(CollectStatus(DaemonRunning(), false, nil, nil))
		fmt.Println("paused")
		return 0, nil
	}
	cfg, err := EnsureConfig()
	if err != nil {
		return 1, err
	}
	if PairByID(cfg, pairID) == nil {
		return 1, fmt.Errorf("unknown pair: %s", pairID)
	}
	if err := SetPairPaused(pairID, true); err != nil {
		return 1, err
	}
	_ = SaveStatus(CollectStatus(DaemonRunning(), false, nil, nil))
	fmt.Println("paused")
	return 0, nil
}

func cmdResume(pairID string) (int, error) {
	if pairID != "" {
		cfg, err := EnsureConfig()
		if err != nil {
			return 1, err
		}
		if PairByID(cfg, pairID) == nil {
			return 1, fmt.Errorf("unknown pair: %s", pairID)
		}
		if err := SetPairPaused(pairID, false); err != nil {
			return 1, err
		}
		if Paused() {
			if err := SetPaused(false); err != nil {
				return 1, err
			}
		}
		_ = SaveStatus(CollectStatus(DaemonRunning(), false, nil, nil))
		fmt.Println("resumed")
		return 0, nil
	}
	if err := SetPaused(false); err != nil {
		return 1, err
	}
	_ = SaveStatus(CollectStatus(DaemonRunning(), false, nil, nil))
	fmt.Println("resumed")
	return 0, nil
}

func cmdAdd(name, local string) (int, error) {
	pair, err := AddPair(name, local)
	if err != nil {
		return 1, err
	}
	fmt.Printf("added %s\n", pair.ID)
	fmt.Printf("local %s\n", pair.Local)
	fmt.Printf("connect with: cloudsync connect %s\n", pair.ID)
	return 0, nil
}

func cmdRemove(pairID string) (int, error) {
	if err := RemovePair(pairID); err != nil {
		return 1, err
	}
	_ = SaveStatus(CollectStatus(DaemonRunning(), false, nil, nil))
	fmt.Println("removed")
	return 0, nil
}

func cmdConnect(pairID string) (int, error) {
	cfg, err := EnsureConfig()
	if err != nil {
		return 1, err
	}
	pair := PairByID(cfg, pairID)
	if pair == nil {
		return 1, fmt.Errorf("unknown pair: %s", pairID)
	}
	if !RcloneAvailable() {
		return 1, fmt.Errorf("rclone not found")
	}
	fmt.Printf("Sign in to Google Drive for %s…\n", firstNonEmpty(pair.Name, pair.ID))
	if err := CreateDriveRemote(pair.Remote, cfg.ClientID, cfg.ClientSecret); err != nil {
		return 1, err
	}
	if err := RefreshPairEmail(pair.ID); err != nil {
		fmt.Fprintf(os.Stderr, "connected, but the Google account email could not be read: %v\n", err)
	}
	_ = SaveStatus(CollectStatus(DaemonRunning(), false, nil, nil))
	fmt.Println("connected")
	return 0, nil
}

func cmdSetClient(clientID, clientSecret string) (int, error) {
	cfg, err := EnsureConfig()
	if err != nil {
		return 1, err
	}
	cfg.ClientID = clientID
	cfg.ClientSecret = clientSecret
	if err := SaveConfig(cfg); err != nil {
		return 1, err
	}
	fmt.Println("saved Google client credentials")
	return 0, nil
}

func cmdSetEngine(pairID, engine string) (int, error) {
	engine = strings.ToLower(strings.TrimSpace(engine))
	if engine != "drive" && engine != "bisync" {
		return 1, fmt.Errorf("engine must be drive or bisync")
	}
	if bisyncRunning() {
		return 1, fmt.Errorf("stop CloudSync sync before changing engine")
	}
	cfg, err := EnsureConfig()
	if err != nil {
		return 1, err
	}
	pair := PairByID(cfg, pairID)
	if pair == nil {
		return 1, fmt.Errorf("unknown pair: %s", pairID)
	}
	pair.Engine = engine
	if err := SaveConfig(cfg); err != nil {
		return 1, err
	}
	_ = SaveStatus(CollectStatus(DaemonRunning(), false, nil, nil))
	fmt.Printf("%s: engine set to %s\n", pair.ID, engine)
	return 0, nil
}

func runDriveCLI(cfg Config, pair Pair, dryRun bool) error {
	client, err := NewDriveClientForPair(cfg, pair)
	if err != nil {
		return err
	}
	report, err := SyncDrivePair(context.Background(), client, pair, DriveSyncOptions{
		DryRun: dryRun,
		OnEvent: func(action, rel string) {
			if action != "adopt" {
				fmt.Printf("  %s: %s\n", action, rel)
				if !dryRun {
					RecordDriveEvent(pair.ID, action, rel, "")
				}
			}
		},
	})
	if err != nil {
		return err
	}
	fmt.Printf("%s (%s): adopted=%d downloaded=%d uploaded=%d moved=%d trashed=%d conflicts=%d\n",
		pair.ID, map[bool]string{true: "dry-run", false: "synced"}[dryRun],
		report.Adopted, report.Downloaded, report.Uploaded, report.Moved, report.Trashed, report.Conflicts)
	return nil
}

func printBisync(pair Pair, dryRun, resync bool) (int, error) {
	if bisyncRunning() {
		return 1, fmt.Errorf("a CloudSync bisync is already running")
	}
	if len(pairFilterNames(pair)) > 0 {
		if err := WritePairFilters(pair); err != nil {
			return 1, err
		}
	}
	code := 0
	for _, side := range SyncSides(pair) {
		if err := EnsureSideCheckFiles(side, !dryRun); err != nil {
			return 1, err
		}
		sideResync := resync || prepareSideResync(side, false)
		sideCode, sideErr := runCLIBisync(side, dryRun, sideResync)
		if sideErr != nil {
			return 1, sideErr
		}
		if sideCode != 0 {
			return sideCode, nil
		}
		if !dryRun && side.Folder != "" {
			_ = MarkFolderSynced(pair.ID, side.Folder)
		}
	}
	if !dryRun && code == 0 {
		_ = ClearNeedsResync(pair.ID)
		_ = SaveFiltersHash(pair)
	}
	return code, nil
}

func runCLIBisync(side SyncSide, dryRun, resync bool) (int, error) {
	for attempt := 0; attempt < 32; attempt++ {
		cmd := rcloneCmd(BisyncSideArgs(side, dryRun, resync)...)
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		var logFile *os.File
		if !dryRun {
			if opened, logErr := os.OpenFile(TransferLogFile(), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600); logErr == nil {
				logFile = opened
				cmd.Stdout = io.MultiWriter(os.Stdout, logFile)
				cmd.Stderr = io.MultiWriter(os.Stderr, logFile)
			}
		}
		err := cmd.Run()
		if logFile != nil {
			_ = logFile.Close()
		}
		if err == nil {
			return 0, nil
		}
		exit, ok := err.(*exec.ExitError)
		if !ok {
			return 1, err
		}
		if !dryRun && logFile != nil && rememberAbusiveFromLog(side, tailFile(TransferLogFile(), 2*1024*1024)) > 0 {
			resync = true
			continue
		}
		if exit.ExitCode() == 7 {
			MarkSideNeedsResync(side)
		}
		return exit.ExitCode(), nil
	}
	return 1, fmt.Errorf("%s: too many Google-blocked files in one sync", side.Pair.ID)
}

func selectedPairs(cfg Config, pairID string) ([]Pair, error) {
	if pairID == "" {
		return cfg.Pairs, nil
	}
	pair := PairByID(cfg, pairID)
	if pair == nil {
		return nil, fmt.Errorf("unknown pair: %s", pairID)
	}
	return []Pair{*pair}, nil
}

func cmdDryRun(pairID string) (int, error) {
	if DaemonRunning() || bisyncRunning() {
		return 1, fmt.Errorf("stop CloudSync sync before a dry-run")
	}
	cfg, err := EnsureConfig()
	if err != nil {
		return 1, err
	}
	pairs, err := selectedPairs(cfg, pairID)
	if err != nil {
		return 1, err
	}
	code := 0
	for _, pair := range pairs {
		if !RemoteReady(pair) {
			fmt.Fprintf(os.Stderr, "%s: not signed in\n", pair.ID)
			code = 1
			continue
		}
		fmt.Printf("== dry-run %s ==\n", pair.ID)
		if pair.Engine == "drive" {
			if err := runDriveCLI(cfg, pair, true); err != nil {
				return 1, err
			}
			continue
		}
		rc, err := printBisync(pair, true, !Bootstrapped(pair.ID))
		if err != nil {
			return 1, err
		}
		if rc != 0 {
			code = rc
		}
	}
	return code, nil
}

func cmdBootstrap(pairID string) (int, error) {
	if DaemonRunning() {
		return 1, fmt.Errorf("stop the CloudSync daemon before bootstrap")
	}
	if bisyncRunning() {
		return 1, fmt.Errorf("a CloudSync bisync is already running")
	}
	cfg, err := EnsureConfig()
	if err != nil {
		return 1, err
	}
	pairs, err := selectedPairs(cfg, pairID)
	if err != nil {
		return 1, err
	}
	for _, pair := range pairs {
		if !RemoteReady(pair) {
			return 1, fmt.Errorf("%s: not signed in", pair.ID)
		}
		fmt.Printf("== bootstrap %s ==\n", pair.ID)
		if pair.Engine == "drive" {
			_ = ResetDriveState(pair.ID)
			if err := runDriveCLI(cfg, pair, false); err != nil {
				return 1, err
			}
			continue
		}
		rc, err := printBisync(pair, false, true)
		if err != nil {
			return 1, err
		}
		if rc != 0 {
			return rc, nil
		}
		if _, err := RefreshShortcuts(pair); err != nil {
			fmt.Fprintf(os.Stderr, "docs refresh: %v\n", err)
		}
		if err := MarkBootstrapped(pair.ID); err != nil {
			return 1, err
		}
	}
	_ = SaveStatus(CollectStatus(DaemonRunning(), false, nil, nil))
	fmt.Println("bootstrapped")
	return 0, nil
}

func cmdSync(pairID string) (int, error) {
	if DaemonRunning() || bisyncRunning() {
		return 1, fmt.Errorf("stop CloudSync sync before a manual sync")
	}
	cfg, err := EnsureConfig()
	if err != nil {
		return 1, err
	}
	pairs, err := selectedPairs(cfg, pairID)
	if err != nil {
		return 1, err
	}
	code := 0
	for _, pair := range pairs {
		if pair.Engine == "drive" {
			if err := runDriveCLI(cfg, pair, false); err != nil {
				return 1, err
			}
			continue
		}
		if !Bootstrapped(pair.ID) {
			fmt.Fprintf(os.Stderr, "%s: run cloudsync bootstrap before live sync\n", pair.ID)
			code = 1
			continue
		}
		if !RemoteReady(pair) {
			fmt.Fprintf(os.Stderr, "%s: not signed in\n", pair.ID)
			code = 1
			continue
		}
		rc, err := printBisync(pair, false, pair.NeedsResync)
		if err != nil {
			return 1, err
		}
		if rc != 0 {
			code = rc
			continue
		}
		if _, err := RefreshShortcuts(pair); err != nil {
			fmt.Fprintf(os.Stderr, "docs refresh: %v\n", err)
		}
	}
	return code, nil
}

func cmdFolders(pairID string) (int, error) {
	if pairID == "" {
		return 1, fmt.Errorf("usage: cloudsync folders <pair>")
	}
	cfg, err := EnsureConfig()
	if err != nil {
		return 1, err
	}
	pair := PairByID(cfg, pairID)
	if pair == nil {
		return 1, fmt.Errorf("unknown pair: %s", pairID)
	}
	folders, err := ListRootFolders(*pair)
	if err != nil {
		return 1, err
	}
	payload := map[string]any{
		"ok":      true,
		"pair":    pair.ID,
		"local":   pair.Local,
		"folders": folders,
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return 1, err
	}
	fmt.Println(string(data))
	return 0, nil
}

func cmdSetFolder(pairID, folder, mode, dest string) (int, error) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "include", "included", "on":
		if err := SetFolderIncluded(pairID, folder, true); err != nil {
			return 1, err
		}
	case "exclude", "excluded", "off":
		if err := SetFolderIncluded(pairID, folder, false); err != nil {
			return 1, err
		}
	case "path", "move", "location":
		if strings.TrimSpace(dest) == "" {
			return 1, fmt.Errorf("usage: cloudsync set-folder <pair> <folder> path <dir|default>")
		}
		if err := SetFolderLocation(pairID, folder, dest); err != nil {
			return 1, err
		}
	default:
		return 1, fmt.Errorf("usage: cloudsync set-folder <pair> <folder> include|exclude|path [dir]")
	}
	return cmdFolders(pairID)
}

func cmdSetRoot(pairID, dest string) (int, error) {
	if err := SetRootLocation(pairID, dest); err != nil {
		return 1, err
	}
	return cmdFolders(pairID)
}

func cmdOpen(pairID string) (int, error) {
	cfg, err := EnsureConfig()
	if err != nil {
		return 1, err
	}
	var pair *Pair
	if pairID != "" {
		pair = PairByID(cfg, pairID)
	} else if len(cfg.Pairs) > 0 {
		pair = &cfg.Pairs[0]
	}
	if pair == nil {
		if pairID != "" {
			return 1, fmt.Errorf("unknown pair: %s", pairID)
		}
		return 1, fmt.Errorf("no pair configured")
	}
	return 0, openLocalFolder(pair.Local)
}

func openLocalFolder(path string) error {
	if path == "" {
		return fmt.Errorf("no local folder")
	}
	// A running Thunar daemon ignores GTK name/class flags, so start a separate instance.
	// --name=floating-window is what Hyprland sees as the window class; --class alone stays "thunar".
	// Class floating-window matches the Hyprland rule that floats, centers, and sizes the window.
	if _, err := exec.LookPath("thunar"); err == nil {
		args := []string{"thunar", "--window", "--class=floating-window", "--name=floating-window", path}
		if _, err := exec.LookPath("dbus-run-session"); err == nil {
			args = append([]string{"dbus-run-session", "--"}, args...)
		}
		return exec.Command(args[0], args[1:]...).Start()
	}
	return exec.Command("xdg-open", path).Start()
}
