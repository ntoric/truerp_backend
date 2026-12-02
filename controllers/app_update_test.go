package controllers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

type appUpdateResponse struct {
	Enabled bool           `json:"enabled"`
	Update  *appUpdateInfo `json:"update"`
}

func TestParseUpdateManifest(t *testing.T) {
	single := []byte(`{"version":"v1.4","url":"https://cdn.test/a.apk","notes":"Faster","min_version":"1.1"}`)
	got, err := parseUpdateManifest(single, "android")
	if err != nil || got == nil || got.Version != "1.4.0" || got.DownloadURL != "https://cdn.test/a.apk" ||
		got.ReleaseNotes != "Faster" || got.MinVersion != "1.1.0" {
		t.Fatalf("single: %+v %v", got, err)
	}

	keyed := []byte(`{"android":{"version":"2.0.0+7","download_url":"https://cdn.test/b.apk"}}`)
	if got, err := parseUpdateManifest(keyed, "android"); err != nil || got.Version != "2.0.0+7" {
		t.Fatalf("keyed: %+v %v", got, err)
	}
	if got, err := parseUpdateManifest(keyed, "ios"); err != nil || got != nil {
		t.Fatalf("keyed, other platform: %+v %v", got, err)
	}

	for name, body := range map[string]string{
		"not json":    `<html>`,
		"bad ver":     `{"version":"latest","download_url":"https://cdn.test/a.apk"}`,
		"http link":   `{"version":"1.0.0","download_url":"http://cdn.test/a.apk"}`,
		"no link":     `{"version":"1.0.0"}`,
		"user in url": `{"version":"1.0.0","download_url":"https://u:p@cdn.test/a.apk"}`,
	} {
		if _, err := parseUpdateManifest([]byte(body), "android"); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestAppUpdateEndpoint(t *testing.T) {
	setupShopAppTest(t)
	if err := utils.DB.AutoMigrate(&models.AppDownloadSettings{}, &models.AppRelease{}); err != nil {
		t.Fatal(err)
	}
	manifest := `{"version":"3.1.0","download_url":"https://cdn.test/m.apk","min_version":"1.0.0"}`
	var fetchErr error
	fetches := 0
	prev := updateManifestFetcher
	updateManifestFetcher = func(_ context.Context, _ string) ([]byte, error) {
		fetches++
		return []byte(manifest), fetchErr
	}
	t.Cleanup(func() {
		updateManifestFetcher = prev
		updateManifestCache.Lock()
		updateManifestCache.entries = map[string]cachedManifest{}
		updateManifestCache.Unlock()
	})

	check := func(platform string) appUpdateResponse {
		t.Helper()
		c, rec := b2bRequest(http.MethodGet, "/api/v1/app-update?platform="+platform, nil, nil)
		GetPublicAppUpdate(c)
		if rec.Code != http.StatusOK {
			t.Fatalf("check %s: %d %s", platform, rec.Code, rec.Body.String())
		}
		var out appUpdateResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	save := func(in appUpdateSettingsInput) int {
		t.Helper()
		c, rec := b2bRequest(http.MethodPut, "/api/v1/admin/downloads/update-check", in, nil)
		AdminUpdateAppUpdateSettings(c)
		return rec.Code
	}

	// Off by default.
	if out := check("android"); out.Enabled || out.Update != nil {
		t.Fatalf("default: %+v", out)
	}

	// Validation.
	if code := save(appUpdateSettingsInput{UpdateCheckEnabled: true, UpdateCheckURL: "http://x.test/m.json"}); code != http.StatusBadRequest {
		t.Fatalf("http url: %d", code)
	}
	if code := save(appUpdateSettingsInput{UpdateCheckEnabled: true, UpdateMinVersion: "soon"}); code != http.StatusBadRequest {
		t.Fatalf("bad min version: %d", code)
	}

	// No URL: newest published Android release of TruERP (not the shop app).
	for _, r := range []models.AppRelease{
		{App: "truerp", Platform: "android", Version: "1.2.0", DownloadURL: "https://cdn.test/12.apk", IsPublished: true},
		{App: "truerp", Platform: "android", Variant: "arm64", Version: "1.3.0", DownloadURL: "https://cdn.test/13.apk", IsPublished: true},
		{App: "truerp", Platform: "android", Version: "9.0.0", DownloadURL: "https://cdn.test/90.apk", IsPublished: false},
		{App: "truerp_shop", Platform: "android", Version: "5.0.0", DownloadURL: "https://cdn.test/shop.apk", IsPublished: true},
	} {
		r := r
		r.ID = uuid.New()
		if err := utils.DB.Create(&r).Error; err != nil {
			t.Fatal(err)
		}
	}
	if code := save(appUpdateSettingsInput{UpdateCheckEnabled: true, UpdateMinVersion: "1.1"}); code != http.StatusOK {
		t.Fatalf("save releases mode: %d", code)
	}
	out := check("android")
	if !out.Enabled || out.Update == nil || out.Update.Version != "1.3.0" || out.Update.MinVersion != "1.1.0" {
		t.Fatalf("releases mode: %+v", out.Update)
	}
	if out := check("ios"); out.Update != nil {
		t.Fatalf("no ios release: %+v", out.Update)
	}

	// Manifest URL wins; the stricter minimum applies.
	if code := save(appUpdateSettingsInput{UpdateCheckEnabled: true, UpdateCheckURL: "https://cdn.test/m.json", UpdateMinVersion: "2.0"}); code != http.StatusOK {
		t.Fatalf("save manifest mode: %d", code)
	}
	out = check("android")
	if out.Update == nil || out.Update.Version != "3.1.0" || out.Update.MinVersion != "2.0.0" {
		t.Fatalf("manifest mode: %+v", out.Update)
	}
	check("android")
	if fetches != 1 {
		t.Fatalf("manifest should be cached, fetched %d times", fetches)
	}

	// A failing manifest offers nothing rather than erroring.
	updateManifestCache.Lock()
	updateManifestCache.entries = map[string]cachedManifest{}
	updateManifestCache.Unlock()
	fetchErr = errors.New("down")
	if out := check("android"); !out.Enabled || out.Update != nil {
		t.Fatalf("broken manifest: %+v", out)
	}

	// The admin test reports the problem.
	c, rec := b2bRequest(http.MethodPost, "/test", appUpdateSettingsInput{UpdateCheckEnabled: true, UpdateCheckURL: "https://cdn.test/m.json"}, gin.Params{})
	AdminTestAppUpdate(c)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("test with broken manifest: %d", rec.Code)
	}

	// Switched off again.
	if code := save(appUpdateSettingsInput{}); code != http.StatusOK {
		t.Fatalf("switch off: %d", code)
	}
	if out := check("android"); out.Enabled || out.Update != nil {
		t.Fatalf("off: %+v", out)
	}
}
