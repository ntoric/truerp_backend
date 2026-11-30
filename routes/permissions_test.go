package routes

import (
	"strings"
	"testing"
	"truerp/middleware"
	"truerp/utils"

	"github.com/gin-gonic/gin"
)

// Every API route behind AuthRequired needs a line in permissionRules:
// uncovered routes are refused for everyone but super admins.
func TestEveryRouteHasAPermissionRule(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	SetupRoutes(r)
	public := []string{"/api/v1/shop/", "/api/v1/portal/", "/api/v1/public/", "/api/v1/hsn/"}
	seen := 0
next:
	for _, route := range r.Routes() {
		if !strings.HasPrefix(route.Path, "/api/v1/") {
			continue
		}
		for _, p := range public {
			if strings.HasPrefix(route.Path, p) {
				continue next
			}
		}
		seen++
		anyOf, open, ok := middleware.RoutePermissions(route.Method, route.Path)
		if !ok {
			t.Errorf("no permission rule for %s %s", route.Method, route.Path)
			continue
		}
		if !open && len(anyOf) == 0 {
			t.Errorf("empty permission rule for %s %s", route.Method, route.Path)
		}
		for _, set := range anyOf {
			for _, key := range set {
				if !utils.IsPermissionKey(key) {
					t.Errorf("%s %s uses unknown permission %q", route.Method, route.Path, key)
				}
			}
		}
	}
	if seen < 500 {
		t.Fatalf("only %d routes checked", seen)
	}
}
