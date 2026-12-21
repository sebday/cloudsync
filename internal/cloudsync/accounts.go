package cloudsync

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func AddPair(name, local string) (Pair, error) {
	cfg, err := EnsureConfig()
	if err != nil {
		return Pair{}, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return Pair{}, fmt.Errorf("account name is required")
	}
	id := uniquePairID(cfg, slugID(name))
	local = strings.TrimSpace(local)
	if local == "" {
		local = defaultLocalPath(cfg, id)
	}
	local = expandHome(local)
	if !filepath.IsAbs(local) {
		abs, err := filepath.Abs(local)
		if err != nil {
			return Pair{}, err
		}
		local = abs
	}
	if err := os.MkdirAll(local, 0o755); err != nil {
		return Pair{}, err
	}
	pair := Pair{
		ID:       id,
		Name:     name,
		Provider: "Google Drive",
		Remote:   "gdrive-" + id,
		Local:    local,
	}
	cfg.Pairs = append(cfg.Pairs, pair)
	if err := SaveConfig(cfg); err != nil {
		return Pair{}, err
	}
	return pair, nil
}

func RemovePair(id string) error {
	cfg, err := EnsureConfig()
	if err != nil {
		return err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("account id is required")
	}
	next := make([]Pair, 0, len(cfg.Pairs))
	found := false
	for _, pair := range cfg.Pairs {
		if pair.ID == id {
			found = true
			continue
		}
		next = append(next, pair)
	}
	if !found {
		return fmt.Errorf("unknown pair: %s", id)
	}
	cfg.Pairs = next
	return SaveConfig(cfg)
}

func RefreshPairEmail(pairID string) error {
	cfg, err := LoadConfig()
	if err != nil {
		return err
	}
	pair := PairByID(cfg, pairID)
	if pair == nil {
		return fmt.Errorf("unknown pair: %s", pairID)
	}
	email, err := driveAccountEmail(pair.Remote)
	if err != nil || email == "" {
		return err
	}
	pair.Email = email
	return SaveConfig(cfg)
}

func slugID(name string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastDash = false
			continue
		}
		if !lastDash && b.Len() > 0 {
			b.WriteByte('-')
			lastDash = true
		}
	}
	id := strings.Trim(b.String(), "-")
	if id == "" {
		return "account"
	}
	return id
}

func uniquePairID(cfg Config, base string) string {
	if base == "" {
		base = "account"
	}
	if pairIDFree(cfg, base) {
		return base
	}
	for i := 2; ; i++ {
		id := fmt.Sprintf("%s-%d", base, i)
		if pairIDFree(cfg, id) {
			return id
		}
	}
}

func pairIDFree(cfg Config, id string) bool {
	if PairByID(cfg, id) != nil {
		return false
	}
	remote := "gdrive-" + id
	for _, pair := range cfg.Pairs {
		if pair.Remote == remote {
			return false
		}
	}
	return true
}

func defaultLocalPath(cfg Config, id string) string {
	if len(cfg.Pairs) == 0 {
		return filepath.Join(homeDir(), "GoogleDrive")
	}
	return filepath.Join(homeDir(), "GoogleDrive-"+id)
}

func driveAccountEmail(remote string) (string, error) {
	if remote == "" {
		return "", fmt.Errorf("remote is required")
	}
	_, _, _, _ = runRclone(20*time.Second, "about", remote+":", "--json")
	token, err := remoteAccessToken(remote)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequest(http.MethodGet, "https://www.googleapis.com/drive/v3/about?fields=user", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("could not read Google account")
	}
	var payload struct {
		User struct {
			EmailAddress string `json:"emailAddress"`
		} `json:"user"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", err
	}
	email := strings.TrimSpace(payload.User.EmailAddress)
	if email == "" {
		return "", fmt.Errorf("Google account email missing")
	}
	return email, nil
}

func remoteAccessToken(remote string) (string, error) {
	raw, err := os.ReadFile(RcloneConfigFile())
	if err != nil {
		return "", err
	}
	section := ""
	for _, line := range strings.Split(string(raw), "\n") {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "[") && strings.HasSuffix(trim, "]") {
			section = strings.TrimSuffix(strings.TrimPrefix(trim, "["), "]")
			continue
		}
		if section != remote || !strings.Contains(trim, "=") {
			continue
		}
		key, value, ok := strings.Cut(trim, "=")
		if !ok || strings.TrimSpace(key) != "token" {
			continue
		}
		var token struct {
			AccessToken string `json:"access_token"`
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(value)), &token); err != nil {
			return "", err
		}
		if token.AccessToken == "" {
			return "", fmt.Errorf("rclone token missing")
		}
		return token.AccessToken, nil
	}
	return "", fmt.Errorf("rclone remote %s is missing", remote)
}
