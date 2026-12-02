package controllers

import (
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

var shopAppVersionPattern = regexp.MustCompile(`^v?(\d{1,6})\.(\d{1,6})(?:\.(\d{1,6}))?(?:\+(\d{1,9}))?$`)

// parseShopAppVersion reads "1.2", "v1.2.0" or "1.2.0+5" into comparable
// parts (major, minor, patch, build).
func parseShopAppVersion(v string) (parts [4]int, ok bool) {
	m := shopAppVersionPattern.FindStringSubmatch(strings.ToLower(strings.TrimSpace(v)))
	if m == nil {
		return parts, false
	}
	for i := range parts {
		parts[i], _ = strconv.Atoi(m[i+1]) // missing parts are 0
	}
	return parts, true
}

// normalizeShopAppVersion gives equal versions the same spelling, so the
// unique index catches "1.2" and "v1.2.0" as one.
func normalizeShopAppVersion(v string) (string, bool) {
	p, ok := parseShopAppVersion(v)
	if !ok {
		return "", false
	}
	out := strconv.Itoa(p[0]) + "." + strconv.Itoa(p[1]) + "." + strconv.Itoa(p[2])
	if p[3] > 0 {
		out += "+" + strconv.Itoa(p[3])
	}
	return out, true
}

func shopAppVersionNewer(a, b string) bool {
	pa, _ := parseShopAppVersion(a)
	pb, _ := parseShopAppVersion(b)
	for i := range pa {
		if pa[i] != pb[i] {
			return pa[i] > pb[i]
		}
	}
	return false
}

// loadShopAppVersions returns every version, newest first.
func loadShopAppVersions(db *gorm.DB) ([]models.ShopAppVersion, error) {
	versions := []models.ShopAppVersion{}
	if err := db.Find(&versions).Error; err != nil {
		return nil, err
	}
	sort.SliceStable(versions, func(i, j int) bool {
		return shopAppVersionNewer(versions[i].Version, versions[j].Version)
	})
	return versions, nil
}

// latestShopAppVersion is the version buyers are offered, or nil.
func latestShopAppVersion(versions []models.ShopAppVersion) *models.ShopAppVersion {
	for i := range versions {
		if versions[i].IsPublished && versions[i].DownloadURL != "" {
			return &versions[i]
		}
	}
	return nil
}

func respondShopAppVersions(c *gin.Context, status int) {
	versions, err := loadShopAppVersions(utils.DB)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load app versions"})
		return
	}
	var liveID *uuid.UUID
	if v := latestShopAppVersion(versions); v != nil {
		liveID = &v.ID
	}
	c.JSON(status, gin.H{"versions": versions, "live_id": liveID})
}

// GetShopAppVersions lists the app versions (super admin).
func GetShopAppVersions(c *gin.Context) { respondShopAppVersions(c, http.StatusOK) }

type shopAppVersionInput struct {
	Version      string `json:"version"`
	DownloadURL  string `json:"download_url"`
	ReleaseNotes string `json:"release_notes"`
	IsPublished  bool   `json:"is_published"`
}

// saveShopAppVersion validates the request into v and stores it.
func saveShopAppVersion(c *gin.Context, v *models.ShopAppVersion, status int) {
	fail := func(code int, msg string) { c.JSON(code, gin.H{"error": msg}) }
	var in shopAppVersionInput
	if err := c.ShouldBindJSON(&in); err != nil {
		fail(http.StatusBadRequest, "Invalid version details")
		return
	}
	version, ok := normalizeShopAppVersion(in.Version)
	if !ok {
		fail(http.StatusBadRequest, "Enter the version like 1.2.0 or 1.2.0+5")
		return
	}
	link := strings.TrimSpace(in.DownloadURL)
	if link != "" {
		// Release builds of the app refuse plain HTTP.
		u, err := url.Parse(link)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || len(link) > 2000 {
			fail(http.StatusBadRequest, "The download link must be a full https:// address")
			return
		}
	}
	var same int64
	if err := utils.DB.Model(&models.ShopAppVersion{}).Where("version = ? AND id <> ?", version, v.ID).Count(&same).Error; err != nil {
		fail(http.StatusInternalServerError, "Failed to save the version")
		return
	}
	if same > 0 {
		fail(http.StatusConflict, "Version "+version+" already exists")
		return
	}
	v.Version = version
	v.DownloadURL = link
	v.ReleaseNotes = truncate(strings.TrimSpace(in.ReleaseNotes), 2000)
	v.IsPublished = in.IsPublished
	if err := utils.DB.Save(v).Error; err != nil {
		fail(http.StatusInternalServerError, "Failed to save the version")
		return
	}
	respondShopAppVersions(c, status)
}

// CreateShopAppVersion adds an app version (super admin).
func CreateShopAppVersion(c *gin.Context) {
	saveShopAppVersion(c, &models.ShopAppVersion{ID: uuid.New()}, http.StatusCreated)
}

func findShopAppVersion(c *gin.Context) (*models.ShopAppVersion, bool) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid version"})
		return nil, false
	}
	var v models.ShopAppVersion
	if err := utils.DB.First(&v, "id = ?", id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "Version not found"})
		} else {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load the version"})
		}
		return nil, false
	}
	return &v, true
}

// UpdateShopAppVersion edits, publishes or unpublishes a version (super admin).
func UpdateShopAppVersion(c *gin.Context) {
	if v, ok := findShopAppVersion(c); ok {
		saveShopAppVersion(c, v, http.StatusOK)
	}
}

// DeleteShopAppVersion removes a version (super admin).
func DeleteShopAppVersion(c *gin.Context) {
	v, ok := findShopAppVersion(c)
	if !ok {
		return
	}
	if err := utils.DB.Delete(v).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to delete the version"})
		return
	}
	respondShopAppVersions(c, http.StatusOK)
}

// GetPublicShopAppVersion tells the buyer app the newest published version
// (no auth). "update" is null when there is nothing to offer.
func GetPublicShopAppVersion(c *gin.Context) {
	versions, err := loadShopAppVersions(utils.DB)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load app version"})
		return
	}
	c.Header("Cache-Control", "no-cache")
	v := latestShopAppVersion(versions)
	if v == nil {
		c.JSON(http.StatusOK, gin.H{"update": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"update": gin.H{
		"version":       v.Version,
		"download_url":  v.DownloadURL,
		"release_notes": v.ReleaseNotes,
		"updated_at":    v.UpdatedAt.UTC().Format(time.RFC3339Nano),
	}})
}
