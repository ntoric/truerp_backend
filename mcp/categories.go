package mcp

import (
	"context"
	"fmt"
	"net/http"
	"strings"
)

// create_categories creates several product categories in one call. It is
// safe to retry: a category whose name already exists under the same parent
// (case-insensitive) is reported as existing instead of being duplicated.
// A parent can be given by id or by name, and the name may refer to a
// category created earlier in the same call ("Electronics", then "Mobiles"
// with parent_name "Electronics").

func init() {
	nativeTools["create_categories"] = createCategoriesTool
}

const maxCategoriesPerCall = 50

type categoryRow struct {
	id, name, parentID string
}

func categoryKey(parentID, name string) string {
	return parentID + "\x00" + strings.ToLower(strings.TrimSpace(name))
}

func createCategoriesTool(ctx context.Context, s *Server, tc *toolContext, args map[string]any) *toolResult {
	items, _ := args["categories"].([]any)
	if len(items) == 0 {
		return errorResult(fmt.Errorf("categories: provide at least one category"))
	}
	if len(items) > maxCategoriesPerCall {
		return errorResult(fmt.Errorf("categories: at most %d per call, got %d; split them into several calls", maxCategoriesPerCall, len(items)))
	}

	// page=1&per_page=0 returns every category (paginated shape, no limit).
	data, err := tc.api.get(ctx, "/api/v1/categories", map[string]any{"page": 1, "per_page": 0})
	if err != nil {
		return errorResult(err)
	}
	byKey := map[string]categoryRow{}    // parent+name → category
	byName := map[string][]categoryRow{} // name → categories (any parent)
	remember := func(r categoryRow) {
		byKey[categoryKey(r.parentID, r.name)] = r
		n := strings.ToLower(strings.TrimSpace(r.name))
		byName[n] = append(byName[n], r)
	}
	for _, row := range rowsOf(data, "categories") {
		remember(categoryRow{id: str(row["id"]), name: str(row["name"]), parentID: str(row["parent_id"])})
	}

	type outcome struct {
		Name     string `json:"name"`
		Status   string `json:"status"` // created | existing | error
		ID       string `json:"id,omitempty"`
		ParentID string `json:"parent_id,omitempty"`
		Error    string `json:"error,omitempty"`
	}
	results := make([]*outcome, len(items))
	pending := make([]int, 0, len(items))
	for i := range items {
		pending = append(pending, i)
	}

	// Resolve parents by name in passes, so a child listed before its parent
	// still works. A pass that makes no progress leaves the rest unresolved.
	for len(pending) > 0 {
		var next []int
		for _, i := range pending {
			item, _ := items[i].(map[string]any)
			name := strings.TrimSpace(str(item["name"]))
			res := &outcome{Name: name}
			if name == "" {
				res.Status, res.Error = "error", "name is required"
				results[i] = res
				continue
			}
			parentID := str(item["parent_id"])
			if parentName := strings.TrimSpace(str(item["parent_name"])); parentID == "" && parentName != "" {
				matches := byName[strings.ToLower(parentName)]
				switch {
				case len(matches) == 1:
					parentID = matches[0].id
				case len(matches) > 1:
					res.Status = "error"
					res.Error = fmt.Sprintf("parent_name %q matches %d categories; pass parent_id instead", parentName, len(matches))
					results[i] = res
					continue
				case batchHasName(items, pending, i, parentName):
					next = append(next, i) // parent is created later in this call
					continue
				default:
					res.Status, res.Error = "error", fmt.Sprintf("no category named %q", parentName)
					results[i] = res
					continue
				}
			}
			res.ParentID = parentID
			if existing, ok := byKey[categoryKey(parentID, name)]; ok {
				res.Status, res.ID = "existing", existing.id
				results[i] = res
				continue
			}
			body := map[string]any{"name": name, "is_active": true}
			if d := str(item["description"]); d != "" {
				body["description"] = d
			}
			if parentID != "" {
				body["parent_id"] = parentID
			}
			if v, ok := item["is_active"].(bool); ok {
				body["is_active"] = v
			}
			created, err := tc.api.request(ctx, http.MethodPost, "/api/v1/categories", requestOpts{body: body})
			if err != nil {
				res.Status, res.Error = "error", err.Error()
				results[i] = res
				continue
			}
			res.Status, res.ID = "created", str(decodeObject(created)["id"])
			remember(categoryRow{id: res.ID, name: name, parentID: parentID})
			results[i] = res
		}
		if len(next) == len(pending) {
			for _, i := range next {
				item, _ := items[i].(map[string]any)
				results[i] = &outcome{
					Name:   strings.TrimSpace(str(item["name"])),
					Status: "error",
					Error:  fmt.Sprintf("parent %q could not be created first (circular or failed parent)", str(item["parent_name"])),
				}
			}
			break
		}
		pending = next
	}

	counts := map[string]int{}
	for _, r := range results {
		counts[r.Status]++
	}
	return s.asResult(map[string]any{
		"created":  counts["created"],
		"existing": counts["existing"],
		"failed":   counts["error"],
		"results":  results,
	})
}

// batchHasName reports whether another still-pending item in this call is
// named name, i.e. a parent that has yet to be created.
func batchHasName(items []any, pending []int, self int, name string) bool {
	for _, j := range pending {
		if j == self {
			continue
		}
		item, _ := items[j].(map[string]any)
		if strings.EqualFold(strings.TrimSpace(str(item["name"])), name) {
			return true
		}
	}
	return false
}
