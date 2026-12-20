package cloudsync

import (
	"os"
)

type Status struct {
	OK            bool             `json:"ok"`
	Error         string           `json:"error"`
	Status        string           `json:"status"`
	Paused        bool             `json:"paused"`
	Accounts      []map[string]any `json:"accounts"`
	Files         []map[string]any `json:"files"`
	Errors        []string         `json:"errors"`
	Recent        []map[string]any `json:"recent"`
	SyncedFiles   int              `json:"syncedFiles"`
	SyncedBytes   int64            `json:"syncedBytes"`
	NeedsSetup    bool             `json:"needsSetup"`
	InsyncRunning bool             `json:"insyncRunning"`
	Daemon        bool             `json:"daemon"`
	GeneratedAt   int64            `json:"generatedAt"`
}

func EmptyStatus(err string) Status {
	return Status{
		OK:          false,
		Error:       err,
		Accounts:    []map[string]any{},
		Files:       []map[string]any{},
		Errors:      []string{},
		Recent:      []map[string]any{},
		NeedsSetup:  true,
		GeneratedAt: Now(),
	}
}

func LoadStatus() Status {
	var payload Status
	if err := ReadJSON(StatusFile(), &payload); err == nil {
		if payload.Accounts == nil {
			payload.Accounts = []map[string]any{}
		}
		if payload.Files == nil {
			payload.Files = []map[string]any{}
		}
		if payload.Errors == nil {
			payload.Errors = []string{}
		}
		if payload.Recent == nil {
			payload.Recent = []map[string]any{}
		}
		return payload
	}
	return CollectStatus(false, false, nil, nil)
}

func SaveStatus(payload Status) error {
	payload.GeneratedAt = Now()
	return WriteJSON(StatusFile(), payload)
}

func Paused() bool {
	_, err := os.Stat(PauseFile())
	return err == nil
}

func PairPaused(pairID string) bool {
	if pairID == "" {
		return false
	}
	_, err := os.Stat(PairPauseFile(pairID))
	return err == nil
}

func SetPairPaused(pairID string, value bool) error {
	if pairID == "" {
		return SetPaused(value)
	}
	if value {
		if err := EnsureDir(StateDir()); err != nil {
			return err
		}
		return os.WriteFile(PairPauseFile(pairID), []byte("1\n"), 0o600)
	}
	if err := os.Remove(PairPauseFile(pairID)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func SetPaused(value bool) error {
	if value {
		if err := EnsureDir(StateDir()); err != nil {
			return err
		}
		return os.WriteFile(PauseFile(), []byte("1\n"), 0o600)
	}
	if err := os.Remove(PauseFile()); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func CollectStatus(daemon, syncing bool, files []map[string]any, errors []string) Status {
	cfg, err := EnsureConfig()
	if err != nil {
		return EmptyStatus(err.Error())
	}
	remotes := map[string]bool{}
	if RcloneAvailable() {
		for _, name := range ListRemotes() {
			remotes[name] = true
		}
	}
	var totals struct {
		Files int   `json:"files"`
		Bytes int64 `json:"bytes"`
	}
	_ = ReadJSON(TotalsFile(), &totals)
	var recent []map[string]any
	_ = ReadJSON(RecentFile(), &recent)
	if recent == nil {
		recent = []map[string]any{}
	}
	boot := map[string]any{}
	_ = ReadJSON(BootstrapFile(), &boot)

	accounts := make([]map[string]any, 0, len(cfg.Pairs))
	setupNeeded := false
	for _, pair := range cfg.Pairs {
		ready := remotes[pair.Remote]
		if !ready {
			setupNeeded = true
		}
		bootstrapped := boot[pair.ID] != nil && boot[pair.ID] != false
		if ready && !bootstrapped {
			setupNeeded = true
		}
		state := "needs sign-in"
		if ready {
			state = "ready"
		}
		account := map[string]any{
			"id":           pair.ID,
			"email":        firstNonEmpty(pair.Email, pair.Name),
			"provider":     firstNonEmpty(pair.Provider, "Google Drive"),
			"name":         firstNonEmpty(pair.Name, pair.ID),
			"local":        pair.Local,
			"remote":       RemoteSpec(pair),
			"ready":        ready,
			"bootstrapped": bootstrapped,
			"state":        state,
			"exclude":      pair.Exclude,
			"paused":       Paused() || PairPaused(pair.ID),
		}
		if ready {
			if quota, ok := AccountQuota(pair); ok {
				account["usedBytes"] = quota.Used
				account["totalBytes"] = quota.Total
				account["freeBytes"] = quota.Free
			}
		}
		accounts = append(accounts, account)
	}

	isPaused := Paused()
	insync := InsyncRunning()
	ok := RcloneAvailable()
	errText := ""
	status := "Idle"
	if !ok {
		errText = "rclone not found"
		status = "Unavailable"
	} else if isPaused {
		status = "Paused"
	} else if syncing {
		status = "Syncing"
	} else if insync {
		status = "Insync still running"
	} else if setupNeeded {
		status = "Setup needed"
	} else if len(errors) > 0 {
		status = "Error"
	}
	if files == nil {
		files = []map[string]any{}
	}
	if isPaused {
		files = []map[string]any{}
	}
	if errors == nil {
		errors = []string{}
	}
	return Status{
		OK:            ok,
		Error:         errText,
		Status:        status,
		Paused:        isPaused,
		Accounts:      accounts,
		Files:         files,
		Errors:        errors,
		Recent:        recent,
		SyncedFiles:   totals.Files,
		SyncedBytes:   totals.Bytes,
		NeedsSetup:    setupNeeded,
		InsyncRunning: insync,
		Daemon:        daemon,
		GeneratedAt:   Now(),
	}
}

func EnrichStatus(payload Status) Status {
	cfg, err := LoadConfig()
	if err != nil {
		return payload
	}
	for i, account := range payload.Accounts {
		id, _ := account["id"].(string)
		pair := PairByID(cfg, id)
		if pair == nil {
			continue
		}
		if _, ok := account["freeBytes"]; !ok && pairRemoteReady(account) {
			if quota, ok := AccountQuota(*pair); ok {
				account["usedBytes"] = quota.Used
				account["totalBytes"] = quota.Total
				account["freeBytes"] = quota.Free
			}
		}
		account["exclude"] = pair.Exclude
		payload.Accounts[i] = account
	}
	if live := LiveTransfers(); len(live) > 0 {
		payload.Files = live
		if !payload.Paused {
			payload.Status = "Syncing"
		}
	}
	payload.Files = FilterActivityFiles(payload.Files)
	return payload
}

func pairRemoteReady(account map[string]any) bool {
	ready, _ := account["ready"].(bool)
	return ready
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
