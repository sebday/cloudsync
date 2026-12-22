package cloudsync

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	driveAPIBase    = "https://www.googleapis.com/drive/v3"
	driveUploadBase = "https://www.googleapis.com/upload/drive/v3"
	oauthTokenURL   = "https://oauth2.googleapis.com/token"
	driveFolderMime = "application/vnd.google-apps.folder"
	driveFileFields = "id,name,mimeType,parents,md5Checksum,size,modifiedTime,version,headRevisionId,trashed"
)

type DriveFile struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	MimeType       string   `json:"mimeType"`
	Parents        []string `json:"parents,omitempty"`
	MD5Checksum    string   `json:"md5Checksum,omitempty"`
	Size           int64    `json:"size,string,omitempty"`
	ModifiedTime   string   `json:"modifiedTime,omitempty"`
	Version        int64    `json:"version,string,omitempty"`
	HeadRevisionID string   `json:"headRevisionId,omitempty"`
	Trashed        bool     `json:"trashed,omitempty"`
}

func (f DriveFile) IsDir() bool {
	return f.MimeType == driveFolderMime
}

func (f DriveFile) IsGoogleDoc() bool {
	_, ok := mimeExt[f.MimeType]
	return ok
}

func (f DriveFile) IsShortcutOrVirtual() bool {
	return strings.HasPrefix(f.MimeType, "application/vnd.google-apps.") && !f.IsDir()
}

func (f DriveFile) ModTime() time.Time {
	if f.ModifiedTime == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339Nano, f.ModifiedTime)
	if err != nil {
		t, _ = time.Parse(time.RFC3339, f.ModifiedTime)
	}
	return t
}

type DriveChange struct {
	FileID  string     `json:"fileId"`
	Removed bool       `json:"removed"`
	File    *DriveFile `json:"file,omitempty"`
}

type ProgressFunc func(done, total int64)

type DriveClient interface {
	GetRootID(ctx context.Context) (string, error)
	GetStartPageToken(ctx context.Context) (string, error)
	ListAllFiles(ctx context.Context) ([]DriveFile, error)
	ListChanges(ctx context.Context, pageToken string) ([]DriveChange, string, error)
	GetFileMeta(ctx context.Context, fileID string) (DriveFile, error)
	DownloadFile(ctx context.Context, fileID string, dst io.Writer, onProgress ProgressFunc) error
	CreateFolder(ctx context.Context, name, parentID string) (DriveFile, error)
	UploadNewFile(ctx context.Context, name, parentID string, src io.Reader, size int64, modTime time.Time, onProgress ProgressFunc) (DriveFile, error)
	UpdateFileContent(ctx context.Context, fileID string, src io.Reader, size int64, modTime time.Time, onProgress ProgressFunc) (DriveFile, error)
	MoveRenameFile(ctx context.Context, fileID, newName, addParent, removeParent string) (DriveFile, error)
	TrashFile(ctx context.Context, fileID string) error
}

type rcloneOAuthToken struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	RefreshToken string `json:"refresh_token"`
	Expiry       string `json:"expiry"`
}

type HTTPDriveClient struct {
	remoteName   string
	clientID     string
	clientSecret string
	apiBase      string
	uploadBase   string
	tokenURL     string
	httpClient   *http.Client

	mu    sync.Mutex
	token rcloneOAuthToken
}

func NewDriveClientForPair(cfg Config, pair Pair) (*HTTPDriveClient, error) {
	sec, err := readRcloneSection(RcloneConfigFile(), pair.Remote)
	if err != nil {
		return nil, fmt.Errorf("read rclone config for %s: %w", pair.Remote, err)
	}
	if sec["token"] == "" {
		return nil, fmt.Errorf("remote %s has no OAuth token; sign in first", pair.Remote)
	}
	var tok rcloneOAuthToken
	if err := json.Unmarshal([]byte(sec["token"]), &tok); err != nil {
		return nil, fmt.Errorf("parse OAuth token for %s: %w", pair.Remote, err)
	}
	clientID := firstNonEmpty(sec["client_id"], cfg.ClientID)
	clientSecret := firstNonEmpty(sec["client_secret"], cfg.ClientSecret)
	transport := &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		MaxIdleConns:        32,
		MaxIdleConnsPerHost: 16,
		MaxConnsPerHost:     16,
		IdleConnTimeout:     90 * time.Second,
		TLSHandshakeTimeout: 15 * time.Second,
		ForceAttemptHTTP2:   true,
	}
	return &HTTPDriveClient{
		remoteName:   pair.Remote,
		clientID:     clientID,
		clientSecret: clientSecret,
		apiBase:      driveAPIBase,
		uploadBase:   driveUploadBase,
		tokenURL:     oauthTokenURL,
		httpClient:   &http.Client{Timeout: 0, Transport: transport},
		token:        tok,
	}, nil
}

func readRcloneSection(path, section string) (map[string]string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	inSection := false
	for _, line := range strings.Split(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") {
			continue
		}
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			name := strings.TrimSpace(trimmed[1 : len(trimmed)-1])
			inSection = (name == section)
			continue
		}
		if !inSection {
			continue
		}
		idx := strings.Index(trimmed, "=")
		if idx <= 0 {
			continue
		}
		key := strings.TrimSpace(trimmed[:idx])
		val := strings.TrimSpace(trimmed[idx+1:])
		out[key] = val
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("remote section [%s] not found", section)
	}
	return out, nil
}

func writeRcloneToken(path, section string, tok rcloneOAuthToken) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	tokBytes, err := json.Marshal(tok)
	if err != nil {
		return err
	}
	tokLine := "token = " + string(tokBytes)
	lines := strings.Split(string(raw), "\n")
	inSection := false
	replaced := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			if inSection && !replaced {
				lines = append(lines[:i], append([]string{tokLine}, lines[i:]...)...)
				replaced = true
				break
			}
			inSection = strings.TrimSpace(trimmed[1:len(trimmed)-1]) == section
			continue
		}
		if inSection && strings.HasPrefix(trimmed, "token") {
			idx := strings.Index(trimmed, "=")
			if idx > 0 && strings.TrimSpace(trimmed[:idx]) == "token" {
				lines[i] = tokLine
				replaced = true
				break
			}
		}
	}
	if inSection && !replaced {
		lines = append(lines, tokLine)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(strings.Join(lines, "\n")), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (c *HTTPDriveClient) accessToken(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token.AccessToken != "" && !tokenExpired(c.token.Expiry) {
		return c.token.AccessToken, nil
	}
	if err := c.refreshLocked(ctx); err != nil {
		return "", err
	}
	return c.token.AccessToken, nil
}

func tokenExpired(expiry string) bool {
	if expiry == "" {
		return true
	}
	t, err := time.Parse(time.RFC3339Nano, expiry)
	if err != nil {
		t, err = time.Parse(time.RFC3339, expiry)
		if err != nil {
			return true
		}
	}
	return time.Until(t) < 2*time.Minute
}

func (c *HTTPDriveClient) refreshLocked(ctx context.Context) error {
	if c.token.RefreshToken == "" {
		return fmt.Errorf("missing refresh token for %s", c.remoteName)
	}
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {c.token.RefreshToken},
	}
	if c.clientID != "" {
		form.Set("client_id", c.clientID)
	}
	if c.clientSecret != "" {
		form.Set("client_secret", c.clientSecret)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("oauth refresh: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("oauth refresh failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var refreshed struct {
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &refreshed); err != nil || refreshed.AccessToken == "" {
		return fmt.Errorf("oauth refresh invalid response")
	}
	c.token.AccessToken = refreshed.AccessToken
	if refreshed.TokenType != "" {
		c.token.TokenType = refreshed.TokenType
	}
	if refreshed.ExpiresIn <= 0 {
		refreshed.ExpiresIn = 3600
	}
	c.token.Expiry = time.Now().Add(time.Duration(refreshed.ExpiresIn) * time.Second).UTC().Format(time.RFC3339Nano)
	if c.remoteName != "" {
		_ = writeRcloneToken(RcloneConfigFile(), c.remoteName, c.token)
	}
	return nil
}

func (c *HTTPDriveClient) doAuthed(ctx context.Context, buildReq func(token string) (*http.Request, error)) (*http.Response, error) {
	var lastErr error
	backoff := 500 * time.Millisecond
	for attempt := 0; attempt < 4; attempt++ {
		tok, err := c.accessToken(ctx)
		if err != nil {
			return nil, err
		}
		req, err := buildReq(tok)
		if err != nil {
			return nil, err
		}
		resp, err := c.httpClient.Do(req)
		if err != nil {
			lastErr = err
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(backoff):
				backoff *= 2
				continue
			}
		}
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			resp.Body.Close()
			c.mu.Lock()
			c.token.Expiry = ""
			c.mu.Unlock()
			continue
		}
		if (resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500) && attempt < 3 {
			resp.Body.Close()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(backoff):
				backoff *= 2
				continue
			}
		}
		return resp, nil
	}
	return nil, lastErr
}

func decodeJSONResponse(resp *http.Response, out any) error {
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32*1024*1024))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("drive API %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(body, out)
}

func (c *HTTPDriveClient) GetRootID(ctx context.Context) (string, error) {
	u := c.apiBase + "/files/root?fields=id"
	resp, err := c.doAuthed(ctx, func(tok string) (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		return req, nil
	})
	if err != nil {
		return "", err
	}
	var res struct {
		ID string `json:"id"`
	}
	if err := decodeJSONResponse(resp, &res); err != nil {
		return "", err
	}
	if res.ID == "" {
		return "", fmt.Errorf("drive root id empty")
	}
	return res.ID, nil
}

func (c *HTTPDriveClient) GetStartPageToken(ctx context.Context) (string, error) {
	u := c.apiBase + "/changes/startPageToken"
	resp, err := c.doAuthed(ctx, func(tok string) (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		return req, nil
	})
	if err != nil {
		return "", err
	}
	var res struct {
		StartPageToken string `json:"startPageToken"`
	}
	if err := decodeJSONResponse(resp, &res); err != nil {
		return "", err
	}
	return res.StartPageToken, nil
}

func (c *HTTPDriveClient) ListAllFiles(ctx context.Context) ([]DriveFile, error) {
	var all []DriveFile
	pageToken := ""
	for {
		params := url.Values{
			"q":        {"trashed = false"},
			"spaces":   {"drive"},
			"pageSize": {"1000"},
			"fields":   {"nextPageToken,files(" + driveFileFields + ")"},
		}
		if pageToken != "" {
			params.Set("pageToken", pageToken)
		}
		u := c.apiBase + "/files?" + params.Encode()
		resp, err := c.doAuthed(ctx, func(tok string) (*http.Request, error) {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
			if err != nil {
				return nil, err
			}
			req.Header.Set("Authorization", "Bearer "+tok)
			return req, nil
		})
		if err != nil {
			return nil, err
		}
		var page struct {
			NextPageToken string      `json:"nextPageToken"`
			Files         []DriveFile `json:"files"`
		}
		if err := decodeJSONResponse(resp, &page); err != nil {
			return nil, err
		}
		all = append(all, page.Files...)
		if page.NextPageToken == "" {
			break
		}
		pageToken = page.NextPageToken
	}
	return all, nil
}

func (c *HTTPDriveClient) ListChanges(ctx context.Context, pageToken string) ([]DriveChange, string, error) {
	var all []DriveChange
	tok := pageToken
	newStart := pageToken
	for {
		params := url.Values{
			"pageToken":      {tok},
			"includeRemoved": {"true"},
			"spaces":         {"drive"},
			"pageSize":       {"1000"},
			"fields":         {"nextPageToken,newStartPageToken,changes(fileId,removed,file(" + driveFileFields + "))"},
		}
		u := c.apiBase + "/changes?" + params.Encode()
		resp, err := c.doAuthed(ctx, func(bearer string) (*http.Request, error) {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
			if err != nil {
				return nil, err
			}
			req.Header.Set("Authorization", "Bearer "+bearer)
			return req, nil
		})
		if err != nil {
			return nil, "", err
		}
		var page struct {
			NextPageToken     string        `json:"nextPageToken"`
			NewStartPageToken string        `json:"newStartPageToken"`
			Changes           []DriveChange `json:"changes"`
		}
		if err := decodeJSONResponse(resp, &page); err != nil {
			return nil, "", err
		}
		all = append(all, page.Changes...)
		if page.NewStartPageToken != "" {
			newStart = page.NewStartPageToken
		}
		if page.NextPageToken == "" {
			break
		}
		tok = page.NextPageToken
	}
	return all, newStart, nil
}

func (c *HTTPDriveClient) GetFileMeta(ctx context.Context, fileID string) (DriveFile, error) {
	u := fmt.Sprintf("%s/files/%s?fields=%s", c.apiBase, url.PathEscape(fileID), url.QueryEscape(driveFileFields))
	resp, err := c.doAuthed(ctx, func(tok string) (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		return req, nil
	})
	if err != nil {
		return DriveFile{}, err
	}
	var f DriveFile
	if err := decodeJSONResponse(resp, &f); err != nil {
		return DriveFile{}, err
	}
	return f, nil
}

func (c *HTTPDriveClient) DownloadFile(ctx context.Context, fileID string, dst io.Writer, onProgress ProgressFunc) error {
	u := fmt.Sprintf("%s/files/%s?alt=media", c.apiBase, url.PathEscape(fileID))
	resp, err := c.doAuthed(ctx, func(tok string) (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		return req, nil
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("download %s failed (%d): %s", fileID, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	total := resp.ContentLength
	var done int64
	buf := make([]byte, 128*1024)
	lastTick := time.Time{}
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return werr
			}
			done += int64(n)
			if onProgress != nil && time.Since(lastTick) >= 250*time.Millisecond {
				onProgress(done, total)
				lastTick = time.Now()
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	if onProgress != nil {
		onProgress(done, total)
	}
	return nil
}

func (c *HTTPDriveClient) CreateFolder(ctx context.Context, name, parentID string) (DriveFile, error) {
	meta := map[string]any{
		"name":     name,
		"mimeType": driveFolderMime,
	}
	if parentID != "" {
		meta["parents"] = []string{parentID}
	}
	payload, _ := json.Marshal(meta)
	u := c.apiBase + "/files?fields=" + url.QueryEscape(driveFileFields)
	resp, err := c.doAuthed(ctx, func(tok string) (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json; charset=UTF-8")
		return req, nil
	})
	if err != nil {
		return DriveFile{}, err
	}
	var f DriveFile
	if err := decodeJSONResponse(resp, &f); err != nil {
		return DriveFile{}, err
	}
	return f, nil
}

func (c *HTTPDriveClient) UploadNewFile(ctx context.Context, name, parentID string, src io.Reader, size int64, modTime time.Time, onProgress ProgressFunc) (DriveFile, error) {
	meta := map[string]any{"name": name}
	if parentID != "" {
		meta["parents"] = []string{parentID}
	}
	if !modTime.IsZero() {
		meta["modifiedTime"] = modTime.UTC().Format(time.RFC3339Nano)
	}
	u := c.uploadBase + "/files?uploadType=resumable&fields=" + url.QueryEscape(driveFileFields)
	return c.resumableUpload(ctx, http.MethodPost, u, meta, src, size, onProgress)
}

func (c *HTTPDriveClient) UpdateFileContent(ctx context.Context, fileID string, src io.Reader, size int64, modTime time.Time, onProgress ProgressFunc) (DriveFile, error) {
	meta := map[string]any{}
	if !modTime.IsZero() {
		meta["modifiedTime"] = modTime.UTC().Format(time.RFC3339Nano)
	}
	u := fmt.Sprintf("%s/files/%s?uploadType=resumable&fields=%s", c.uploadBase, url.PathEscape(fileID), url.QueryEscape(driveFileFields))
	return c.resumableUpload(ctx, http.MethodPatch, u, meta, src, size, onProgress)
}

const uploadChunkBytes = 8 * 1024 * 1024 // 8 MiB (multiple of 256 KiB as required by Drive resumable uploads)

func (c *HTTPDriveClient) resumableUpload(
	ctx context.Context,
	method string,
	initURL string,
	meta map[string]any,
	src io.Reader,
	size int64,
	onProgress ProgressFunc,
) (DriveFile, error) {
	metaBytes, _ := json.Marshal(meta)
	initResp, err := c.doAuthed(ctx, func(tok string) (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, method, initURL, bytes.NewReader(metaBytes))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json; charset=UTF-8")
		req.Header.Set("X-Upload-Content-Length", strconv.FormatInt(size, 10))
		return req, nil
	})
	if err != nil {
		return DriveFile{}, err
	}
	sessionURL := initResp.Header.Get("Location")
	if initResp.StatusCode < 200 || initResp.StatusCode >= 300 || sessionURL == "" {
		body, _ := io.ReadAll(io.LimitReader(initResp.Body, 4096))
		initResp.Body.Close()
		return DriveFile{}, fmt.Errorf("resumable init failed (%d): %s", initResp.StatusCode, strings.TrimSpace(string(body)))
	}
	initResp.Body.Close()

	// 0-byte file completes with a single empty PUT.
	if size == 0 {
		resp, err := c.doAuthed(ctx, func(tok string) (*http.Request, error) {
			req, err := http.NewRequestWithContext(ctx, http.MethodPut, sessionURL, nil)
			if err != nil {
				return nil, err
			}
			req.Header.Set("Authorization", "Bearer "+tok)
			req.ContentLength = 0
			return req, nil
		})
		if err != nil {
			return DriveFile{}, err
		}
		var f DriveFile
		if err := decodeJSONResponse(resp, &f); err != nil {
			return DriveFile{}, err
		}
		if onProgress != nil {
			onProgress(0, 0)
		}
		return f, nil
	}

	buf := make([]byte, uploadChunkBytes)
	var offset int64
	for offset < size {
		want := uploadChunkBytes
		if remain := size - offset; remain < int64(want) {
			want = int(remain)
		}
		n, readErr := io.ReadFull(src, buf[:want])
		if readErr != nil && readErr != io.ErrUnexpectedEOF && readErr != io.EOF {
			return DriveFile{}, readErr
		}
		if n == 0 {
			break
		}
		chunk := buf[:n]
		end := offset + int64(n) - 1
		contentRange := fmt.Sprintf("bytes %d-%d/%d", offset, end, size)
		resp, err := c.doAuthed(ctx, func(tok string) (*http.Request, error) {
			req, err := http.NewRequestWithContext(ctx, http.MethodPut, sessionURL, bytes.NewReader(chunk))
			if err != nil {
				return nil, err
			}
			req.Header.Set("Authorization", "Bearer "+tok)
			req.Header.Set("Content-Range", contentRange)
			req.ContentLength = int64(n)
			return req, nil
		})
		if err != nil {
			return DriveFile{}, err
		}
		offset += int64(n)
		if onProgress != nil {
			onProgress(offset, size)
		}
		if resp.StatusCode == http.StatusPermanentRedirect || resp.StatusCode == 308 {
			resp.Body.Close()
			continue
		}
		var f DriveFile
		if err := decodeJSONResponse(resp, &f); err != nil {
			return DriveFile{}, err
		}
		return f, nil
	}
	return DriveFile{}, fmt.Errorf("resumable upload ended without completion")
}

func (c *HTTPDriveClient) MoveRenameFile(ctx context.Context, fileID, newName, addParent, removeParent string) (DriveFile, error) {
	params := url.Values{"fields": {driveFileFields}}
	if addParent != "" {
		params.Set("addParents", addParent)
	}
	if removeParent != "" {
		params.Set("removeParents", removeParent)
	}
	meta := map[string]any{}
	if newName != "" {
		meta["name"] = newName
	}
	payload, _ := json.Marshal(meta)
	u := fmt.Sprintf("%s/files/%s?%s", c.apiBase, url.PathEscape(fileID), params.Encode())
	resp, err := c.doAuthed(ctx, func(tok string) (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPatch, u, bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json; charset=UTF-8")
		return req, nil
	})
	if err != nil {
		return DriveFile{}, err
	}
	var f DriveFile
	if err := decodeJSONResponse(resp, &f); err != nil {
		return DriveFile{}, err
	}
	return f, nil
}

func (c *HTTPDriveClient) TrashFile(ctx context.Context, fileID string) error {
	payload := []byte(`{"trashed":true}`)
	u := fmt.Sprintf("%s/files/%s?fields=id,trashed", c.apiBase, url.PathEscape(fileID))
	resp, err := c.doAuthed(ctx, func(tok string) (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPatch, u, bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json; charset=UTF-8")
		return req, nil
	})
	if err != nil {
		return err
	}
	return decodeJSONResponse(resp, nil)
}
