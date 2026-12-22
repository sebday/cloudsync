package cloudsync

import (
	"os"
	"strings"
)

type Config struct {
	IntervalSec  int    `json:"intervalSec"`
	ClientID     string `json:"clientId"`
	ClientSecret string `json:"clientSecret"`
	Pairs        []Pair `json:"pairs"`
}

func DefaultConfig() Config {
	return Config{
		IntervalSec: 120,
		Pairs:       DefaultPairs(),
	}
}

func EnsureConfig() (Config, error) {
	if err := EnsureDir(ConfigDir()); err != nil {
		return Config{}, err
	}
	if err := EnsureDir(StateDir()); err != nil {
		return Config{}, err
	}
	if _, err := os.Stat(ConfigFile()); os.IsNotExist(err) {
		if err := WriteJSON(ConfigFile(), DefaultConfig()); err != nil {
			return Config{}, err
		}
	}
	if _, err := os.Stat(FiltersFile()); os.IsNotExist(err) {
		if err := os.WriteFile(FiltersFile(), []byte(DefaultFilters), 0o600); err != nil {
			return Config{}, err
		}
	}
	if _, err := os.Stat(RcloneConfigFile()); os.IsNotExist(err) {
		if err := os.WriteFile(RcloneConfigFile(), nil, 0o600); err != nil {
			return Config{}, err
		}
	}
	_ = os.Chmod(RcloneConfigFile(), 0o600)
	return LoadConfig()
}

func LoadConfig() (Config, error) {
	cfg := DefaultConfig()
	var raw Config
	if err := ReadJSON(ConfigFile(), &raw); err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return cfg, err
	}
	if raw.IntervalSec > 0 {
		cfg.IntervalSec = raw.IntervalSec
	}
	if cfg.IntervalSec < 30 {
		cfg.IntervalSec = 30
	}
	cfg.ClientID = raw.ClientID
	cfg.ClientSecret = raw.ClientSecret
	if len(raw.Pairs) == 0 {
		cfg.Pairs = []Pair{}
		return cfg, nil
	}
	cleaned := make([]Pair, 0, len(raw.Pairs))
	for _, item := range raw.Pairs {
		id := strings.TrimSpace(item.ID)
		local := strings.TrimSpace(item.Local)
		remote := strings.TrimSpace(item.Remote)
		if id == "" || local == "" || remote == "" {
			continue
		}
		name := item.Name
		if name == "" {
			name = id
		}
		provider := item.Provider
		if provider == "" {
			provider = "Google Drive"
		}
		engine := strings.ToLower(strings.TrimSpace(item.Engine))
		if engine != "drive" && engine != "bisync" {
			engine = ""
		}
		cleaned = append(cleaned, Pair{
			ID:           id,
			Name:         name,
			Email:        item.Email,
			Provider:     provider,
			Remote:       remote,
			RemotePath:   item.RemotePath,
			Local:        expandHome(local),
			Engine:       engine,
			Exclude:      cleanExclude(item.Exclude),
			FolderLocals: cleanFolderLocals(item.FolderLocals),
			NeedsResync:  item.NeedsResync,
		})
	}
	if len(cleaned) > 0 {
		cfg.Pairs = cleaned
	}
	return cfg, nil
}

func SaveConfig(cfg Config) error {
	return WriteJSON(ConfigFile(), cfg)
}

func cleanFolderLocals(locals map[string]string) map[string]string {
	if len(locals) == 0 {
		return nil
	}
	out := map[string]string{}
	for name, path := range locals {
		name = strings.TrimSpace(name)
		path = strings.TrimSpace(expandHome(path))
		if name == "" || strings.Contains(name, "/") || name == "." || name == ".." || path == "" {
			continue
		}
		out[name] = path
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func cleanExclude(names []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(names))
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" || strings.Contains(name, "/") || name == "." || name == ".." || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

func PairByID(cfg Config, id string) *Pair {
	for i := range cfg.Pairs {
		if cfg.Pairs[i].ID == id {
			return &cfg.Pairs[i]
		}
	}
	return nil
}

func RemoteSpec(pair Pair) string {
	path := strings.Trim(pair.RemotePath, "/")
	if path != "" {
		return pair.Remote + ":" + path
	}
	return pair.Remote + ":"
}
