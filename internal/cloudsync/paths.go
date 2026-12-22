package cloudsync

import (
	"os"
	"path/filepath"
)

func homeDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return home
}

func envOr(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func ConfigDir() string {
	if override := os.Getenv("CLOUDSYNC_CONFIG"); override != "" {
		return override
	}
	base := envOr("XDG_CONFIG_HOME", filepath.Join(homeDir(), ".config"))
	return filepath.Join(base, "cloudsync")
}

func StateDir() string {
	if override := os.Getenv("CLOUDSYNC_STATE"); override != "" {
		return override
	}
	base := envOr("XDG_STATE_HOME", filepath.Join(homeDir(), ".local", "state"))
	return filepath.Join(base, "cloudsync")
}

func ConfigFile() string       { return filepath.Join(ConfigDir(), "config.json") }
func RcloneConfigFile() string { return filepath.Join(ConfigDir(), "rclone.conf") }
func FiltersFile() string      { return filepath.Join(ConfigDir(), "filters.txt") }
func StatusFile() string       { return filepath.Join(StateDir(), "status.json") }
func PauseFile() string        { return filepath.Join(StateDir(), "paused") }
func PairPauseFile(pairID string) string {
	return filepath.Join(StateDir(), "paused-"+pairID)
}
func PIDFile() string         { return filepath.Join(StateDir(), "cloudsyncd.pid") }
func LogFile() string         { return filepath.Join(StateDir(), "cloudsync.log") }
func RecentFile() string      { return filepath.Join(StateDir(), "recent.json") }
func TotalsFile() string      { return filepath.Join(StateDir(), "totals.json") }
func BootstrapFile() string   { return filepath.Join(StateDir(), "bootstrapped.json") }
func QuotaFile() string       { return filepath.Join(StateDir(), "quota.json") }
func TransferLogFile() string { return filepath.Join(StateDir(), "transfers.log") }
func PairFiltersFile(pairID string) string {
	return filepath.Join(ConfigDir(), "filters-"+pairID+".txt")
}
func PairFiltersHashFile(pairID string) string {
	return filepath.Join(StateDir(), "filters-"+pairID+".sha256")
}
func FolderSyncFile(pairID, folder string) string {
	return filepath.Join(StateDir(), "folder-synced-"+pairID+"-"+folder)
}

type Pair struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	Email        string            `json:"email"`
	Provider     string            `json:"provider"`
	Remote       string            `json:"remote"`
	RemotePath   string            `json:"remotePath"`
	Local        string            `json:"local"`
	Engine       string            `json:"engine,omitempty"`
	Exclude      []string          `json:"exclude,omitempty"`
	FolderLocals map[string]string `json:"folderLocals,omitempty"`
	NeedsResync  bool              `json:"needsResync,omitempty"`
}

func DefaultPairs() []Pair {
	return []Pair{
		{
			ID:       "home",
			Name:     "Home",
			Email:    "sebday@gmail.com",
			Provider: "Google Drive",
			Remote:   "gdrive-home",
			Local:    "/mnt/internal",
		},
		{
			ID:       "work",
			Name:     "Work",
			Email:    "seb@day.marketing",
			Provider: "Google Drive",
			Remote:   "gdrive-work",
			Local:    "/home/seb/GoogleWork",
		},
	}
}

const DefaultFilters = `# CloudSync rclone filters. One rule per line.
# Google Docs stay in Drive; local shortcut files are left untouched.
- .Trash-1000/**
- .Trash-*/**
- **/.Trash-1000/**
- *.gdoc
- *.gsheet
- *.gslides
- *.gdraw
- *.gform
- *.gdsheet
- *.gddoc
- *.gdslides
- *.gdlink
- *.gdform
- *.gmap
- *.gsite
- .insync/**
- **/.insync/**
- *.insyncdl
- **/.~*
- .DS_Store
- **/.DS_Store
- ~$*
- **/~$*
`
