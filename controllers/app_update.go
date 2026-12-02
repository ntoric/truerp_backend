package controllers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// In-app update checks for the TruERP mobile app.
//
// Super admins switch checks on in Developer Settings → App Downloads and
// either point them at a JSON manifest (UpdateCheckURL) or leave the URL empty
// to offer the newest published release from the Downloads page. The app
// calls GET /api/v1/app-update and compares versions itself.
//
// Manifest format (all fields except version and download_url optional):
//
//	{"version": "1.4.0+12", "download_url": "https://…/truerp.apk",
//	 "release_notes": "…", "min_version": "1.2.0"}
//
// or one object per platform: {"android": {…}, "ios": {…}}.

const (
	updateManifestMaxBytes = 256 << 10
	updateManifestTimeout  = 8 * time.Second
	updateManifestCacheFor = 5 * time.Minute
)

var updateAppPlatforms = map[string]bool{"android": true, "ios": true}

// appUpdateInfo is what the app is told about the version on offer.
type appUpdateInfo struct {
	Version      string `json:"version"`
	DownloadURL  string `json:"download_url"`
	ReleaseNotes string `json:"release_notes"`
	MinVersion   string `json:"min_version,omitempty"`
}

type updateManifestEntry struct {
	Version      string `json:"version"`
	DownloadURL  string `json:"download_url"`
	URL          string `json:"url"`
	ReleaseNotes string `json:"release_notes"`
	Notes        string `json:"notes"`
	MinVersion   string `json:"min_version"`
}

// updateManifestFetcher is swapped out in tests.
var updateManifestFetcher = fetchUpdateManifest

var updateManifestCache = struct {
	sync.Mutex
	entries map[string]cachedManifest
}{entries: map[string]cachedManifest{}}

type cachedManifest struct {
	body []byte
	at   time.Time
}

// validUpdateURL accepts absolute https links without credentials.
func validUpdateURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && len(raw) <= 2000
}

func fetchUpdateManifest(ctx context.Context, link string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, updateManifestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "TruERP-UpdateCheck/1.0")
	client := &http.Client{
		Timeout: updateManifestTimeout,
		// Stay on https across redirects.
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) >= 5 || r.URL.Scheme != "https" {
				return errors.New("redirect not allowed")
			}
			return nil
		},
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("couldn't reach the update URL: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the update URL answered with HTTP %d", res.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, updateManifestMaxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("couldn't read the update URL: %w", err)
	}
	if len(body) > updateManifestMaxBytes {
		return nil, errors.New("the update manifest is larger than 256 KB")
	}
	return body, nil
}

// cachedUpdateManifest fetches link, reusing a recent copy unless fresh is set.
func cachedUpdateManifest(ctx context.Context, link string, fresh bool) ([]byte, error) {
	updateManifestCache.Lock()
	hit, ok := updateManifestCache.entries[link]
	updateManifestCache.Unlock()
	if ok && !fresh && time.Since(hit.at) < updateManifestCacheFor {
		return hit.body, nil
	}
	body, err := updateManifestFetcher(ctx, link)
	if err != nil {
		return nil, err
	}
	updateManifestCache.Lock()
	updateManifestCache.entries = map[string]cachedManifest{link: {body: body, at: time.Now()}}
	updateManifestCache.Unlock()
	return body, nil
}

// parseUpdateManifest reads a manifest for platform: either a single entry or
// one keyed by platform name.
func parseUpdateManifest(body []byte, platform string) (*appUpdateInfo, error) {
	var root map[string]json.RawMessage
	if err := json.Unmarshal(body, &root); err != nil {
		return nil, errors.New("the update URL didn't return a JSON object")
	}
	raw := json.RawMessage(body)
	if p, ok := root[platform]; ok {
		raw = p
	} else if _, ok := root["version"]; !ok {
		// Keyed by platform, but nothing for this one.
		return nil, nil
	}
	var e updateManifestEntry
	if err := json.Unmarshal(raw, &e); err != nil {
		return nil, errors.New("the " + platform + " entry in the manifest isn't valid")
	}
	version, ok := normalizeShopAppVersion(e.Version)
	if !ok {
		return nil, errors.New(`the manifest's "version" must look like 1.2.0 or 1.2.0+5`)
	}
	link := strings.TrimSpace(e.DownloadURL)
	if link == "" {
		link = strings.TrimSpace(e.URL)
	}
	if !validUpdateURL(link) {
		return nil, errors.New(`the manifest's "download_url" must be a full https:// address`)
	}
	notes := e.ReleaseNotes
	if notes == "" {
		notes = e.Notes
	}
	info := &appUpdateInfo{Version: version, DownloadURL: link, ReleaseNotes: truncate(strings.TrimSpace(notes), 2000)}
	if mv, ok := normalizeShopAppVersion(e.MinVersion); ok {
		info.MinVersion = mv
	}
	return info, nil
}

// releaseUpdate offers the newest published TruERP release for platform.
func releaseUpdate(platform string) (*appUpdateInfo, error) {
	releases, err := loadAppReleases(utils.DB)
	if err != nil {
		return nil, err
	}
	var best *models.AppRelease
	for _, r := range liveAppReleases(releases) {
		if r.App == "truerp" && r.Platform == platform && (best == nil || shopAppVersionNewer(r.Version, best.Version)) {
			r := r
			best = &r
		}
	}
	if best != nil {
		return &appUpdateInfo{Version: best.Version, DownloadURL: best.DownloadURL, ReleaseNotes: best.ReleaseNotes}, nil
	}
	return nil, nil
}

// resolveAppUpdate works out what to offer on platform. A nil result with no
// error means nothing is on offer.
func resolveAppUpdate(ctx context.Context, s *models.AppDownloadSettings, platform string, fresh bool) (*appUpdateInfo, error) {
	var info *appUpdateInfo
	var err error
	if link := strings.TrimSpace(s.UpdateCheckURL); link != "" {
		var body []byte
		if body, err = cachedUpdateManifest(ctx, link, fresh); err != nil {
			return nil, err
		}
		info, err = parseUpdateManifest(body, platform)
	} else {
		info, err = releaseUpdate(platform)
	}
	if err != nil || info == nil {
		return nil, err
	}
	// The stricter of the two minimums applies.
	if mv, ok := normalizeShopAppVersion(s.UpdateMinVersion); ok &&
		(info.MinVersion == "" || shopAppVersionNewer(mv, info.MinVersion)) {
		info.MinVersion = mv
	}
	return info, nil
}

// GetPublicAppUpdate tells the TruERP mobile app which version is on offer
// (no auth: the app checks before and after sign-in).
// GET /api/v1/app-update?platform=android
func GetPublicAppUpdate(c *gin.Context) {
	c.Header("Cache-Control", "no-cache")
	platform := strings.ToLower(c.DefaultQuery("platform", "android"))
	if !updateAppPlatforms[platform] {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Unknown platform"})
		return
	}
	s, err := loadAppDownloadSettings(utils.DB)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load update settings"})
		return
	}
	if !s.UpdateCheckEnabled {
		c.JSON(http.StatusOK, gin.H{"enabled": false, "update": nil})
		return
	}
	info, err := resolveAppUpdate(c.Request.Context(), s, platform, false)
	if err != nil {
		// A broken manifest shouldn't nag users; the admin sees it in "Test".
		c.JSON(http.StatusOK, gin.H{"enabled": true, "update": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"enabled": true, "update": info})
}

type appUpdateSettingsInput struct {
	UpdateCheckEnabled bool   `json:"update_check_enabled"`
	UpdateCheckURL     string `json:"update_check_url"`
	UpdateMinVersion   string `json:"update_min_version"`
}

// bindAppUpdateSettings validates the request into s.
func bindAppUpdateSettings(c *gin.Context, s *models.AppDownloadSettings) bool {
	var in appUpdateSettingsInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid update settings"})
		return false
	}
	link := strings.TrimSpace(in.UpdateCheckURL)
	if link != "" && !validUpdateURL(link) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "The update URL must be a full https:// address"})
		return false
	}
	minVersion := ""
	if v := strings.TrimSpace(in.UpdateMinVersion); v != "" {
		var ok bool
		if minVersion, ok = normalizeShopAppVersion(v); !ok {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Enter the minimum version like 1.2.0 or 1.2.0+5"})
			return false
		}
	}
	s.UpdateCheckEnabled = in.UpdateCheckEnabled
	s.UpdateCheckURL = link
	s.UpdateMinVersion = minVersion
	return true
}

// AdminUpdateAppUpdateSettings saves the in-app update settings (super admin).
// PUT /api/v1/admin/downloads/update-check
func AdminUpdateAppUpdateSettings(c *gin.Context) {
	s, err := loadAppDownloadSettings(utils.DB)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to save update settings"})
		return
	}
	if !bindAppUpdateSettings(c, s) {
		return
	}
	if s.ID == uuid.Nil {
		s.ID = uuid.New()
	}
	if err := utils.DB.Save(s).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to save update settings"})
		return
	}
	respondAppDownloads(c, http.StatusOK)
}

// AdminTestAppUpdate shows what the app would be offered with the settings in
// the request (saved or not), fetching the manifest afresh (super admin).
// POST /api/v1/admin/downloads/update-check/test
func AdminTestAppUpdate(c *gin.Context) {
	s, err := loadAppDownloadSettings(utils.DB)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load update settings"})
		return
	}
	draft := *s
	if !bindAppUpdateSettings(c, &draft) {
		return
	}
	out := gin.H{}
	for _, platform := range []string{"android", "ios"} {
		info, err := resolveAppUpdate(c.Request.Context(), &draft, platform, true)
		switch {
		case err != nil:
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		case info == nil:
			out[platform] = nil
		default:
			out[platform] = info
		}
	}
	c.JSON(http.StatusOK, gin.H{"results": out})
}
