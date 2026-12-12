package controllers

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

func getProductsWithETag(t *testing.T, userID uuid.UUID, ifNoneMatch string) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/products", func(c *gin.Context) {
		c.Set("user_id", userID)
		GetProducts(c)
	})
	req := httptest.NewRequest(http.MethodGet, "/products", nil)
	if ifNoneMatch != "" {
		req.Header.Set("If-None-Match", ifNoneMatch)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// Runs the revalidation contract with and without the shared cache.
func TestGetProductsRevalidation(t *testing.T) {
	for _, mode := range []string{"body hash (no Redis)", "catalog version (Redis)"} {
		t.Run(mode, func(t *testing.T) {
			db := setupStockCheckTestDB(t)
			utils.RegisterCatalogVersionHooks(db)
			if mode == "catalog version (Redis)" {
				t.Cleanup(utils.UseInMemoryCatalogVersions())
			}
			userID := uuid.New()
			product := seedStockCheckProduct(t, db, userID, "Ajwa Dates", "", 5)

			first := getProductsWithETag(t, userID, "")
			etag := first.Header().Get("ETag")
			if first.Code != http.StatusOK || etag == "" {
				t.Fatalf("first fetch: status %d, ETag %q", first.Code, etag)
			}
			if cc := first.Header().Get("Cache-Control"); cc != "private, no-cache" {
				t.Fatalf("Cache-Control = %q", cc)
			}

			again := getProductsWithETag(t, userID, etag)
			if again.Code != http.StatusNotModified || again.Body.Len() != 0 {
				t.Fatalf("unchanged catalog: status %d, %d body bytes; want 304 and empty", again.Code, again.Body.Len())
			}

			// A sale changes stock: the old ETag must no longer match.
			if err := db.Model(&models.InventoryStock{}).
				Where("user_id = ? AND product_id = ?", userID, product.ID).
				Update("available_qty", 3).Error; err != nil {
				t.Fatal(err)
			}
			afterStock := getProductsWithETag(t, userID, etag)
			if afterStock.Code != http.StatusOK || afterStock.Header().Get("ETag") == etag {
				t.Fatalf("after a stock change: status %d, ETag unchanged=%v", afterStock.Code, afterStock.Header().Get("ETag") == etag)
			}

			// Another store's request with this ETag must not get a 304.
			otherStore := getProductsWithETag(t, uuid.New(), afterStock.Header().Get("ETag"))
			if otherStore.Code != http.StatusOK {
				t.Fatalf("other store reused the ETag: status %d", otherStore.Code)
			}
		})
	}
}
