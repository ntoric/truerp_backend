package controllers

import (
	"encoding/json"
	"net/http"
	"testing"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
)

type versionsResponse struct {
	Versions []models.ShopAppVersion `json:"versions"`
	LiveID   *string                 `json:"live_id"`
	Error    string                  `json:"error"`
}

func versionCall(t *testing.T, h gin.HandlerFunc, method, id string, body interface{}) (int, versionsResponse) {
	t.Helper()
	c, rec := b2bRequest(method, "/api/v1/shop-app/versions", body, gin.Params{{Key: "id", Value: id}})
	h(c)
	var out versionsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return rec.Code, out
}

func publicVersion(t *testing.T) map[string]string {
	t.Helper()
	c, rec := b2bRequest(http.MethodGet, "/api/v1/shop-app/version", nil, nil)
	GetPublicShopAppVersion(c)
	var out struct {
		Update map[string]string `json:"update"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("public version %d: %s", rec.Code, rec.Body.String())
	}
	return out.Update
}

func TestShopAppVersions(t *testing.T) {
	setupShopAppTest(t)
	if err := utils.DB.AutoMigrate(&models.ShopAppVersion{}); err != nil {
		t.Fatal(err)
	}
	if publicVersion(t) != nil {
		t.Fatal("nothing published yet")
	}

	add := func(version, link string, published bool) (int, versionsResponse) {
		return versionCall(t, CreateShopAppVersion, http.MethodPost, "", shopAppVersionInput{Version: version, DownloadURL: link, IsPublished: published})
	}
	for _, bad := range []struct{ version, link string }{
		{"", ""}, {"one", ""}, {"1", ""}, {"1.2.3.4", ""}, {"1.2.0-beta", ""},
		{"1.2.0", "http://cdn.test/a.apk"}, {"1.2.0", "cdn.test/a.apk"}, {"1.2.0", "javascript:alert(1)"},
	} {
		if code, _ := add(bad.version, bad.link, true); code != http.StatusBadRequest {
			t.Errorf("%+v: got %d, want 400", bad, code)
		}
	}

	if code, _ := add("v1.9", "https://cdn.test/19.apk", true); code != http.StatusCreated {
		t.Fatalf("create: %d", code)
	}
	if code, _ := add("1.9.0", "", false); code != http.StatusConflict {
		t.Fatalf("duplicate: got %d, want 409", code)
	}
	// Published without a link, and unpublished, are never offered.
	add("3.0.0", "", true)
	add("2.0.0", "https://cdn.test/20.apk", false)
	if got := publicVersion(t); got["version"] != "1.9.0" || got["download_url"] != "https://cdn.test/19.apk" {
		t.Fatalf("offered %v, want 1.9.0", got)
	}

	// 1.10 is newer than 1.9, and a build number breaks ties.
	add("1.10.0", "https://cdn.test/110.apk", true)
	_, list := add("1.10.0+2", "https://cdn.test/1102.apk", true)
	if got := publicVersion(t); got["version"] != "1.10.0+2" {
		t.Fatalf("offered %v, want 1.10.0+2", got)
	}
	order := []string{"3.0.0", "2.0.0", "1.10.0+2", "1.10.0", "1.9.0"}
	for i, v := range list.Versions {
		if v.Version != order[i] {
			t.Fatalf("order[%d] = %s, want %s", i, v.Version, order[i])
		}
	}
	live := list.Versions[2].ID.String()
	if list.LiveID == nil || *list.LiveID != live {
		t.Fatalf("live_id = %v, want %s", list.LiveID, live)
	}

	// Unpublishing falls back to the previous version; deleting too.
	if code, _ := versionCall(t, UpdateShopAppVersion, http.MethodPut, live, shopAppVersionInput{Version: "1.10.0+2", DownloadURL: "https://cdn.test/1102.apk"}); code != http.StatusOK {
		t.Fatalf("unpublish: %d", code)
	}
	if got := publicVersion(t); got["version"] != "1.10.0" {
		t.Fatalf("offered %v, want 1.10.0", got)
	}
	if code, _ := versionCall(t, DeleteShopAppVersion, http.MethodDelete, list.Versions[3].ID.String(), nil); code != http.StatusOK {
		t.Fatal("delete failed")
	}
	if got := publicVersion(t); got["version"] != "1.9.0" {
		t.Fatalf("offered %v, want 1.9.0", got)
	}
	if code, _ := versionCall(t, DeleteShopAppVersion, http.MethodDelete, live[:8], nil); code != http.StatusBadRequest {
		t.Error("bad id should be refused")
	}
}
