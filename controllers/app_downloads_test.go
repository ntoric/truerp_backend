package controllers

import (
	"encoding/json"
	"net/http"
	"testing"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
)

type appDownloadsResponse struct {
	Enabled  bool                       `json:"enabled"`
	Message  string                     `json:"message"`
	Title    string                     `json:"title"`
	Settings models.AppDownloadSettings `json:"settings"`
	Releases []models.AppRelease        `json:"releases"`
	LiveIDs  []string                   `json:"live_ids"`
}

func downloadsCall(t *testing.T, h gin.HandlerFunc, method, id string, body interface{}) (int, appDownloadsResponse) {
	t.Helper()
	c, rec := b2bRequest(method, "/api/v1/downloads", body, gin.Params{{Key: "id", Value: id}})
	h(c)
	var out appDownloadsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return rec.Code, out
}

func TestAppDownloads(t *testing.T) {
	setupShopAppTest(t)
	if err := utils.DB.AutoMigrate(&models.AppDownloadSettings{}, &models.AppRelease{}); err != nil {
		t.Fatal(err)
	}
	public := func() appDownloadsResponse {
		code, out := downloadsCall(t, GetPublicAppDownloads, http.MethodGet, "", nil)
		if code != http.StatusOK {
			t.Fatalf("public: %d", code)
		}
		return out
	}
	if p := public(); !p.Enabled || len(p.Releases) != 0 {
		t.Fatalf("defaults: %+v", p)
	}

	valid := appReleaseInput{App: "truerp", Platform: "windows", Version: "1.9", DownloadURL: "https://cdn.test/19.exe", IsPublished: true}
	add := func(change func(*appReleaseInput)) int {
		in := valid
		change(&in)
		code, _ := downloadsCall(t, AdminCreateAppRelease, http.MethodPost, "", in)
		return code
	}
	for name, change := range map[string]func(*appReleaseInput){
		"app":      func(r *appReleaseInput) { r.App = "other" },
		"platform": func(r *appReleaseInput) { r.Platform = "" },
		"version":  func(r *appReleaseInput) { r.Version = "one" },
		"no link":  func(r *appReleaseInput) { r.DownloadURL = "" },
		"http":     func(r *appReleaseInput) { r.DownloadURL = "http://cdn.test/a" },
		"script":   func(r *appReleaseInput) { r.DownloadURL = "javascript:alert(1)" },
	} {
		if code := add(change); code != http.StatusBadRequest {
			t.Errorf("%s: got %d, want 400", name, code)
		}
	}
	for _, change := range []func(*appReleaseInput){
		func(r *appReleaseInput) {},
		func(r *appReleaseInput) { r.Version = "1.10" },
		func(r *appReleaseInput) { r.Version = "2.0"; r.IsPublished = false },
		func(r *appReleaseInput) { r.Variant = "ARM" },
		func(r *appReleaseInput) { r.Platform = "android" },
		func(r *appReleaseInput) { r.App = "truerp_shop"; r.Platform = "android" },
	} {
		if code := add(change); code != http.StatusCreated {
			t.Fatalf("create: %d", code)
		}
	}
	if code := add(func(r *appReleaseInput) { r.Variant = " arm "; r.Version = "v1.9.0" }); code != http.StatusConflict {
		t.Fatalf("duplicate: %d", code)
	}

	// The newest published release of each build, never an unpublished one.
	p := public()
	if len(p.Releases) != 4 {
		t.Fatalf("live: %+v", p.Releases)
	}
	var win models.AppRelease
	for _, r := range p.Releases {
		if r.Platform == "windows" && r.Variant == "" {
			win = r
		}
	}
	if win.Version != "1.10.0" {
		t.Fatalf("windows = %q, want 1.10.0", win.Version)
	}

	unpublish := valid
	unpublish.Version, unpublish.IsPublished = "1.10", false
	if code, out := downloadsCall(t, AdminUpdateAppRelease, http.MethodPut, win.ID.String(), unpublish); code != http.StatusOK || len(out.LiveIDs) != 4 {
		t.Fatalf("unpublish: %d %v", code, out.LiveIDs)
	}
	for _, r := range public().Releases {
		if r.Version == "1.10.0" {
			t.Fatal("unpublished release still public")
		}
	}
	if code, out := downloadsCall(t, AdminDeleteAppRelease, http.MethodDelete, win.ID.String(), nil); code != http.StatusOK || len(out.Releases) != 5 {
		t.Fatalf("delete: %d", code)
	}
	if code, _ := downloadsCall(t, AdminDeleteAppRelease, http.MethodDelete, win.ID.String(), nil); code != http.StatusNotFound {
		t.Fatalf("delete twice: %d", code)
	}

	// Switched off on the very first save: no links leak.
	settings := gin.H{"is_enabled": false, "title": "Get it", "unavailable_message": "Back soon"}
	if code, out := downloadsCall(t, AdminUpdateAppDownloadSettings, http.MethodPut, "", settings); code != http.StatusOK || out.Settings.IsEnabled {
		t.Fatalf("disable: %d", code)
	}
	if p := public(); p.Enabled || p.Message != "Back soon" || len(p.Releases) != 0 {
		t.Fatalf("disabled: %+v", p)
	}
	settings["is_enabled"] = true
	downloadsCall(t, AdminUpdateAppDownloadSettings, http.MethodPut, "", settings)
	if p := public(); !p.Enabled || p.Title != "Get it" || len(p.Releases) != 4 {
		t.Fatalf("enabled: %+v", p)
	}
	if code, _ := downloadsCall(t, AdminUpdateAppDownloadSettings, http.MethodPut, "", gin.H{}); code != http.StatusBadRequest {
		t.Error("missing is_enabled should be refused")
	}
	var rows int64
	if utils.DB.Model(&models.AppDownloadSettings{}).Count(&rows); rows != 1 {
		t.Errorf("settings rows = %d", rows)
	}
}
