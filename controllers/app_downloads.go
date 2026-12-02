package controllers

import (
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

var appReleaseApps = map[string]bool{"truerp": true, "truerp_shop": true}

var appReleasePlatforms = map[string]bool{"windows": true, "macos": true, "linux": true, "android": true, "ios": true}

// loadAppDownloadSettings returns the saved settings, or the defaults.
func loadAppDownloadSettings(db *gorm.DB) (*models.AppDownloadSettings, error) {
	var s models.AppDownloadSettings
	err := db.Order("created_at").First(&s).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return &models.AppDownloadSettings{IsEnabled: true}, nil
	}
	if err != nil {
		return nil, err
	}
	return &s, nil
}

// loadAppReleases returns every release, newest version first.
func loadAppReleases(db *gorm.DB) ([]models.AppRelease, error) {
	releases := []models.AppRelease{}
	if err := db.Order("app, platform, variant").Find(&releases).Error; err != nil {
		return nil, err
	}
	sort.SliceStable(releases, func(i, j int) bool {
		return shopAppVersionNewer(releases[i].Version, releases[j].Version)
	})
	return releases, nil
}

// liveAppReleases picks the newest published release per app, platform and
// variant from a newest-first list.
func liveAppReleases(releases []models.AppRelease) []models.AppRelease {
	live := []models.AppRelease{}
	seen := map[string]bool{}
	for _, r := range releases {
		key := r.App + "|" + r.Platform + "|" + strings.ToLower(r.Variant)
		if r.IsPublished && !seen[key] {
			seen[key] = true
			live = append(live, r)
		}
	}
	sort.SliceStable(live, func(i, j int) bool {
		return strings.ToLower(live[i].Variant) < strings.ToLower(live[j].Variant)
	})
	return live
}

// GetPublicAppDownloads serves the public Downloads page (no auth).
func GetPublicAppDownloads(c *gin.Context) {
	c.Header("Cache-Control", "no-cache")
	settings, err := loadAppDownloadSettings(utils.DB)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load downloads"})
		return
	}
	if !settings.IsEnabled {
		c.JSON(http.StatusOK, gin.H{"enabled": false, "message": settings.UnavailableMessage, "releases": []gin.H{}})
		return
	}
	releases, err := loadAppReleases(utils.DB)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load downloads"})
		return
	}
	out := []gin.H{}
	for _, r := range liveAppReleases(releases) {
		out = append(out, gin.H{
			"id": r.ID, "app": r.App, "platform": r.Platform, "variant": r.Variant, "version": r.Version,
			"download_url": r.DownloadURL, "file_size": r.FileSize, "requirements": r.Requirements,
			"release_notes": r.ReleaseNotes,
		})
	}
	c.JSON(http.StatusOK, gin.H{"enabled": true, "title": settings.Title, "subtitle": settings.Subtitle, "releases": out})
}

func respondAppDownloads(c *gin.Context, status int) {
	settings, err := loadAppDownloadSettings(utils.DB)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load downloads"})
		return
	}
	releases, err := loadAppReleases(utils.DB)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load downloads"})
		return
	}
	liveIDs := []uuid.UUID{}
	for _, r := range liveAppReleases(releases) {
		liveIDs = append(liveIDs, r.ID)
	}
	c.JSON(status, gin.H{"settings": settings, "releases": releases, "live_ids": liveIDs})
}

// AdminGetAppDownloads returns the page settings and every release (super admin).
func AdminGetAppDownloads(c *gin.Context) { respondAppDownloads(c, http.StatusOK) }

type appDownloadSettingsInput struct {
	IsEnabled          *bool  `json:"is_enabled" binding:"required"`
	Title              string `json:"title"`
	Subtitle           string `json:"subtitle"`
	UnavailableMessage string `json:"unavailable_message"`
}

// AdminUpdateAppDownloadSettings saves the page settings (super admin).
func AdminUpdateAppDownloadSettings(c *gin.Context) {
	var in appDownloadSettingsInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid settings"})
		return
	}
	s, err := loadAppDownloadSettings(utils.DB)
	if err == nil {
		if s.ID == uuid.Nil {
			s.ID = uuid.New()
		}
		s.IsEnabled = *in.IsEnabled
		s.Title = truncate(strings.TrimSpace(in.Title), 120)
		s.Subtitle = truncate(strings.TrimSpace(in.Subtitle), 500)
		s.UnavailableMessage = truncate(strings.TrimSpace(in.UnavailableMessage), 500)
		err = utils.DB.Save(s).Error
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to save settings"})
		return
	}
	respondAppDownloads(c, http.StatusOK)
}

type appReleaseInput struct {
	App          string `json:"app"`
	Platform     string `json:"platform"`
	Variant      string `json:"variant"`
	Version      string `json:"version"`
	DownloadURL  string `json:"download_url"`
	FileSize     string `json:"file_size"`
	Requirements string `json:"requirements"`
	ReleaseNotes string `json:"release_notes"`
	IsPublished  bool   `json:"is_published"`
}

// saveAppRelease validates the request into r and stores it.
func saveAppRelease(c *gin.Context, r *models.AppRelease, status int) {
	fail := func(code int, msg string) { c.JSON(code, gin.H{"error": msg}) }
	var in appReleaseInput
	if err := c.ShouldBindJSON(&in); err != nil {
		fail(http.StatusBadRequest, "Invalid release details")
		return
	}
	if !appReleaseApps[in.App] {
		fail(http.StatusBadRequest, "Choose an app")
		return
	}
	if !appReleasePlatforms[in.Platform] {
		fail(http.StatusBadRequest, "Choose a platform")
		return
	}
	version, ok := normalizeShopAppVersion(in.Version)
	if !ok {
		fail(http.StatusBadRequest, "Enter the version like 1.2.0 or 1.2.0+5")
		return
	}
	link := strings.TrimSpace(in.DownloadURL)
	u, err := url.Parse(link)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || len(link) > 2000 {
		fail(http.StatusBadRequest, "The download link must be a full https:// address")
		return
	}
	variant := truncate(strings.Join(strings.Fields(in.Variant), " "), 40)
	var same int64
	if err := utils.DB.Model(&models.AppRelease{}).
		Where("app = ? AND platform = ? AND LOWER(variant) = ? AND version = ? AND id <> ?",
			in.App, in.Platform, strings.ToLower(variant), version, r.ID).
		Count(&same).Error; err != nil {
		fail(http.StatusInternalServerError, "Failed to save the release")
		return
	}
	if same > 0 {
		fail(http.StatusConflict, "Version "+version+" already exists for this platform and variant")
		return
	}
	r.App, r.Platform, r.Variant, r.Version, r.DownloadURL = in.App, in.Platform, variant, version, link
	r.FileSize = truncate(strings.TrimSpace(in.FileSize), 20)
	r.Requirements = truncate(strings.TrimSpace(in.Requirements), 100)
	r.ReleaseNotes = truncate(strings.TrimSpace(in.ReleaseNotes), 2000)
	r.IsPublished = in.IsPublished
	if err := utils.DB.Save(r).Error; err != nil {
		fail(http.StatusInternalServerError, "Failed to save the release")
		return
	}
	respondAppDownloads(c, status)
}

// AdminCreateAppRelease adds a release (super admin).
func AdminCreateAppRelease(c *gin.Context) {
	saveAppRelease(c, &models.AppRelease{ID: uuid.New()}, http.StatusCreated)
}

func findAppRelease(c *gin.Context) (*models.AppRelease, bool) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid release"})
		return nil, false
	}
	var r models.AppRelease
	if err := utils.DB.First(&r, "id = ?", id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "Release not found"})
		} else {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load the release"})
		}
		return nil, false
	}
	return &r, true
}

// AdminUpdateAppRelease edits, publishes or unpublishes a release (super admin).
func AdminUpdateAppRelease(c *gin.Context) {
	if r, ok := findAppRelease(c); ok {
		saveAppRelease(c, r, http.StatusOK)
	}
}

// AdminDeleteAppRelease removes a release (super admin).
func AdminDeleteAppRelease(c *gin.Context) {
	r, ok := findAppRelease(c)
	if !ok {
		return
	}
	if err := utils.DB.Delete(r).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to delete the release"})
		return
	}
	respondAppDownloads(c, http.StatusOK)
}
