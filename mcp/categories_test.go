package mcp_test

import (
	"encoding/json"
	"testing"

	"truerp/models"
	"truerp/utils"
)

type categoriesReply struct {
	Created  int `json:"created"`
	Existing int `json:"existing"`
	Failed   int `json:"failed"`
	Results  []struct {
		Name     string `json:"name"`
		Status   string `json:"status"`
		ID       string `json:"id"`
		ParentID string `json:"parent_id"`
		Error    string `json:"error"`
	} `json:"results"`
}

func createCategories(t *testing.T, f fixture, tok, sid, args string) categoriesReply {
	t.Helper()
	res := f.call(t, tok, sid, "create_categories", args)
	if res.IsError {
		t.Fatalf("create_categories: %s", text(res))
	}
	var r categoriesReply
	if err := json.Unmarshal([]byte(text(res)), &r); err != nil {
		t.Fatalf("bad reply: %s", text(res))
	}
	return r
}

func TestCreateCategories(t *testing.T) {
	f := setup(t)
	tok := f.token(t, f.owner, "read write")
	sid := f.open(t, "?toolsets=essentials", tok)

	// Child listed before its parent; parent resolved by name in the same call.
	r := createCategories(t, f, tok, sid, `{"categories":[
		{"name":"Mobiles","parent_name":"Electronics"},
		{"name":"Electronics","description":"Gadgets"},
		{"name":"Archived","is_active":false},
		{"name":"Toys","parent_name":"Nope"}
	]}`)
	if r.Created != 3 || r.Failed != 1 || r.Results[3].Status != "error" {
		t.Fatalf("first call: %+v", r)
	}
	electronics, mobiles := r.Results[1], r.Results[0]
	if mobiles.ParentID != electronics.ID || electronics.ID == "" {
		t.Fatalf("Mobiles not nested under Electronics: %+v", r.Results)
	}

	var archived models.Category
	utils.DB.Where("id = ?", r.Results[2].ID).First(&archived)
	if archived.IsActive {
		t.Error("is_active:false was stored as active")
	}

	// Retrying (different case) creates nothing new.
	r = createCategories(t, f, tok, sid, `{"categories":[{"name":"electronics"},{"name":"MOBILES","parent_name":"Electronics"}]}`)
	if r.Created != 0 || r.Existing != 2 || r.Results[0].ID != electronics.ID || r.Results[1].ID != mobiles.ID {
		t.Fatalf("retry: %+v", r)
	}
	var n int64
	utils.DB.Model(&models.Category{}).Where("LOWER(name) = ?", "electronics").Count(&n)
	if n != 1 {
		t.Errorf("%d Electronics categories, want 1", n)
	}

	// A read-only token cannot create.
	ro := f.token(t, f.owner, "read")
	roSid := f.open(t, "?toolsets=essentials", ro)
	if r := createCategories(t, f, ro, roSid, `{"categories":[{"name":"Books"}]}`); r.Failed != 1 || r.Created != 0 {
		t.Fatalf("read-only token created a category: %+v", r)
	}
}
