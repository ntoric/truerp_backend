package controllers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

type subCategoryFixture struct {
	t      *testing.T
	db     *gorm.DB
	userID uuid.UUID
}

func newSubCategoryFixture(t *testing.T) *subCategoryFixture {
	db := setupProductListTestDB(t)
	if err := db.AutoMigrate(&models.Promotion{}); err != nil {
		t.Fatal(err)
	}
	// Every pooled connection to file::memory: is its own empty database.
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	return &subCategoryFixture{t: t, db: db, userID: uuid.New()}
}

func (f *subCategoryFixture) call(h gin.HandlerFunc, id, body string, wantCode int) map[string]interface{} {
	f.t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set("user_id", f.userID)
	c.Params = gin.Params{{Key: "id", Value: id}}
	h(c)
	if rec.Code != wantCode {
		f.t.Fatalf("status = %d, want %d: %s", rec.Code, wantCode, rec.Body.String())
	}
	out := map[string]interface{}{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return out
}

func (f *subCategoryFixture) category(name string, parent *uuid.UUID) uuid.UUID {
	f.t.Helper()
	cat := models.Category{ID: uuid.New(), UserID: f.userID, Name: name, ParentID: parent, IsActive: true}
	if err := f.db.Create(&cat).Error; err != nil {
		f.t.Fatal(err)
	}
	return cat.ID
}

func (f *subCategoryFixture) product(category, sub string) uuid.UUID {
	f.t.Helper()
	id := uuid.New()
	p := models.Product{ID: id, UserID: f.userID, Name: "P " + id.String(), SKU: id.String(), Category: category, SubCategory: sub, IsActive: true}
	if err := f.db.Create(&p).Error; err != nil {
		f.t.Fatal(err)
	}
	return id
}

func (f *subCategoryFixture) wantProduct(id uuid.UUID, category, sub string) models.Product {
	f.t.Helper()
	var p models.Product
	if err := f.db.First(&p, "id = ?", id).Error; err != nil {
		f.t.Fatal(err)
	}
	if p.Category != category || p.SubCategory != sub {
		f.t.Fatalf("product filed under %q/%q, want %q/%q", p.Category, p.SubCategory, category, sub)
	}
	return p
}

func TestSubCategoryNestingRules(t *testing.T) {
	f := newSubCategoryFixture(t)
	food, drinks := f.category("Food", nil), f.category("Drinks", nil)
	snacks := f.category("Snacks", &food)

	f.call(CreateCategory, "", `{"name":" Snacks ","parent_id":"`+drinks.String()+`"}`, 201) // same name, other parent
	f.call(CreateCategory, "", `{"name":"snacks","parent_id":"`+food.String()+`"}`, 409)
	f.call(CreateCategory, "", `{"name":"Chips","parent_id":"`+snacks.String()+`"}`, 400) // third level
	f.call(CreateCategory, "", `{"name":"X","parent_id":"`+uuid.NewString()+`"}`, 400)
	f.call(UpdateCategory, food.String(), `{"parent_id":"`+drinks.String()+`"}`, 400) // has children
	f.call(UpdateCategory, food.String(), `{"parent_id":"`+food.String()+`"}`, 400)
	f.call(UpdateCategory, snacks.String(), `{"parent_id":"`+drinks.String()+`"}`, 409) // name taken there

	// Another store's category is not a valid parent.
	other := models.Category{ID: uuid.New(), UserID: uuid.New(), Name: "Theirs", IsActive: true}
	f.db.Create(&other)
	f.call(CreateCategory, "", `{"name":"X","parent_id":"`+other.ID.String()+`"}`, 400)

	out := f.call(BulkCreateCategories, "", `{"categories":[{"name":"Snacks","parent_id":"`+food.String()+`"},{"name":"Food","parent_id":"`+food.String()+`"},{"name":"food"}]}`, 201)
	if out["created_count"] != 1.0 || out["skipped_count"] != 2.0 {
		t.Fatalf("bulk create: %v", out)
	}
}

func TestUpdateCategoryCarriesProducts(t *testing.T) {
	f := newSubCategoryFixture(t)
	food, drinks := f.category("Food", nil), f.category("Drinks", nil)
	snacks := f.category("Snacks", &food)
	inSub, inTop := f.product("Food", "Snacks"), f.product("Food", "")
	promo := models.Promotion{ID: uuid.New(), UserID: f.userID, Name: "Sale", ApplyTo: "categories", Categories: models.StringList{"Food", "Drinks"}}
	if err := f.db.Create(&promo).Error; err != nil {
		t.Fatal(err)
	}

	// Omitting parent_id keeps the parent; the switch reaches only the sub's products.
	f.call(UpdateCategory, snacks.String(), `{"name":"Snacks","is_active":false}`, 200)
	if f.wantProduct(inSub, "Food", "Snacks").IsActive || !f.wantProduct(inTop, "Food", "").IsActive {
		t.Fatal("disabling a sub-category must disable its own products only")
	}
	var sub models.Category
	f.db.First(&sub, "id = ?", snacks)
	if sub.ParentID == nil || *sub.ParentID != food || sub.IsActive {
		t.Fatalf("sub-category after toggle: %+v", sub)
	}
	// Omitting is_active keeps it.
	f.call(UpdateCategory, snacks.String(), `{"name":"Munchies"}`, 200)
	if f.wantProduct(inSub, "Food", "Munchies").IsActive {
		t.Fatal("rename re-enabled the products")
	}
	f.call(UpdateCategory, food.String(), `{"name":"Groceries"}`, 200)
	f.wantProduct(inSub, "Groceries", "Munchies")
	f.wantProduct(inTop, "Groceries", "")
	f.db.First(&promo, "id = ?", promo.ID)
	if strings.Join(promo.Categories, ",") != "Groceries,Drinks" {
		t.Fatalf("promotion categories = %v", promo.Categories)
	}
	f.call(UpdateCategory, snacks.String(), `{"parent_id":"`+drinks.String()+`"}`, 200)
	f.wantProduct(inSub, "Drinks", "Munchies")
	f.call(UpdateCategory, snacks.String(), `{"parent_id":null}`, 200)
	f.wantProduct(inSub, "Munchies", "")
	f.call(UpdateCategory, snacks.String(), `{"parent_id":"`+food.String()+`"}`, 200)
	f.wantProduct(inSub, "Groceries", "Munchies")

	// A parent's switch reaches sub-categories and their products.
	f.call(BulkUpdateCategoryStatus, "", `{"ids":["`+food.String()+`"],"is_active":true}`, 200)
	f.db.First(&sub, "id = ?", snacks)
	if !sub.IsActive || !f.wantProduct(inSub, "Groceries", "Munchies").IsActive {
		t.Fatal("enabling the parent must enable its sub-categories and products")
	}
}

func TestDeleteCategoryWithSubCategories(t *testing.T) {
	f := newSubCategoryFixture(t)
	food := f.category("Food", nil)
	snacks, dairy := f.category("Snacks", &food), f.category("Dairy", &food)
	p := f.product("Food", "Snacks")

	f.call(DeleteCategory, food.String(), "", 409)
	f.call(BulkDeleteCategories, "", `{"ids":["`+food.String()+`","`+snacks.String()+`"]}`, 409)
	f.wantProduct(p, "Food", "Snacks")
	f.call(DeleteCategory, snacks.String(), "", 200)
	f.wantProduct(p, "Food", "")
	f.call(BulkDeleteCategories, "", `{"ids":["`+food.String()+`","`+dairy.String()+`"]}`, 200)
	var left int64
	f.db.Model(&models.Category{}).Where("user_id = ?", f.userID).Count(&left)
	if left != 0 {
		t.Fatalf("%d categories left", left)
	}
}

func TestResolveProductCategory(t *testing.T) {
	f := newSubCategoryFixture(t)
	food, drinks := f.category("Food", nil), f.category("Drinks", nil)
	f.category("Snacks", &food)
	f.category("Imported", &food)
	f.category("Imported", &drinks)

	for _, tc := range []struct{ cat, sub, wantCat, wantSub string }{
		{"food", "snacks", "Food", "Snacks"},
		{"Snacks", "", "Food", "Snacks"}, // flat-list client picked the child
		{"Imported", "", "Imported", ""}, // ambiguous: left as sent
		{"Unlisted", "", "Unlisted", ""}, // free text still accepted
		{"", "", utils.DefaultCategoryName, ""},
	} {
		cat, sub, err := resolveProductCategory(f.db, f.userID, tc.cat, tc.sub)
		if err != nil || cat != tc.wantCat || sub != tc.wantSub {
			t.Errorf("resolve(%q,%q) = %q,%q,%v; want %q,%q", tc.cat, tc.sub, cat, sub, err, tc.wantCat, tc.wantSub)
		}
	}
	if _, _, err := resolveProductCategory(f.db, f.userID, "Drinks", "Snacks"); err == nil {
		t.Error("a sub-category of another category must be rejected")
	}
}

func TestUpdateProductSubCategory(t *testing.T) {
	f := newSubCategoryFixture(t)
	food := f.category("Food", nil)
	f.category("Drinks", nil)
	f.category("Snacks", &food)
	p := f.product("Food", "")
	f.db.Model(&models.Product{}).Where("id = ?", p).Update("plu", "7")
	put := func(body string, code int) { t.Helper(); f.call(UpdateProduct, p.String(), body, code) }

	put(`{"category":"Food","sub_category":"Snacks","is_active":true}`, 200)
	f.wantProduct(p, "Food", "Snacks")
	put(`{"category":"Food","is_active":true}`, 200) // older client: kept
	f.wantProduct(p, "Food", "Snacks")
	put(`{"category":"Drinks","sub_category":"Snacks"}`, 400)
	put(`{"category":"Food","sub_category":""}`, 200)
	f.wantProduct(p, "Food", "")
	put(`{"sub_category":"Snacks"}`, 200)
	put(`{"category":"Drinks"}`, 200) // changing category drops a stale sub
	f.wantProduct(p, "Drinks", "")
}

func TestProductAndCategoryListsWithSubCategories(t *testing.T) {
	f := newSubCategoryFixture(t)
	zoo, food := f.category("Zoo", nil), f.category("Food", nil)
	f.category("Animals", &zoo)
	f.category("Snacks", &food)
	f.product("Food", "Snacks")
	f.product("Food", "")

	c, rec := newListContext("/products", "?page=1&category=Food&sub_category=Snacks")
	c.Set("user_id", f.userID)
	GetProducts(c)
	var products struct{ Total int }
	_ = json.Unmarshal(rec.Body.Bytes(), &products)
	if products.Total != 1 {
		t.Fatalf("filtered total = %d: %s", products.Total, rec.Body.String())
	}

	names := func(query string) string {
		t.Helper()
		c, rec := newListContext("/categories", query)
		c.Set("user_id", f.userID)
		GetCategories(c)
		var rows []models.Category
		if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil {
			t.Fatalf("%v: %s", err, rec.Body.String())
		}
		out := []string{}
		for _, r := range rows {
			n := r.Name
			if r.Parent != nil {
				n = r.Parent.Name + ">" + n
			}
			out = append(out, n)
		}
		return strings.Join(out, ",")
	}
	if got := names("?sort=tree"); got != "Food,Food>Snacks,General,Zoo,Zoo>Animals" {
		t.Errorf("tree = %s", got)
	}
	if got := names("?parent_id=none"); got != "Food,General,Zoo" {
		t.Errorf("top level = %s", got)
	}
}

func TestImportsCreateSubCategories(t *testing.T) {
	f := newSubCategoryFixture(t)
	res, errs, err := importCategoriesRows(f.userID, []byte("Name,Description,Parent Category,Is Active\nSnacks,,Food,true\nFood,,,true\nSnacks,,,true\nLost,,Nowhere,true\n"), nil)
	if err != nil || res["imported"] != 3 || len(errs) != 1 {
		t.Fatalf("categories: %v %v %v", res, errs, err)
	}
	res, errs, err = importProductsRows(f.userID, []byte("Name,Category,Sub Category,PLU\nA,food,snacks,1\nB,Toys,Cars,2\nC,Toys,,3\n"), nil)
	if err != nil || res["imported"] != 3 || len(errs) != 0 {
		t.Fatalf("products: %v %v %v", res, errs, err)
	}
	for name, want := range map[string]string{"A": "Food/Snacks", "B": "Toys/Cars", "C": "Toys/"} {
		var p models.Product
		f.db.First(&p, "user_id = ? AND name = ?", f.userID, name)
		if got := p.Category + "/" + p.SubCategory; got != want {
			t.Errorf("%s = %s, want %s", name, got, want)
		}
	}
	if matches, _ := subCategoriesNamed(f.db, f.userID, "Toys", "Cars"); len(matches) != 1 {
		t.Error("import did not create the missing sub-category")
	}
}
