package mcp

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

// Argument validation for the JSON Schema subset the catalog uses (type,
// properties, required, additionalProperties, items, enum, format uuid/email,
// minimum/maximum/exclusiveMinimum, minLength/maxLength, minItems, default,
// anyOf). It behaves like the zod schemas the catalog was generated from:
//   - unknown keys of a closed object (additionalProperties: false) are dropped,
//   - defaults fill missing properties,
//   - an optional property sent as null is treated as omitted.

var (
	uuidRe  = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	emailRe = regexp.MustCompile(`^[^\s@]+@[^\s@]+\.[^\s@]+$`)
	// search returns ids like "invoice:<uuid>"; models often pass those
	// straight to get_invoice & co, so a uuid field accepts and strips them.
	prefixedUUIDRe = regexp.MustCompile(`^[a-z_]+:([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})$`)
)

type schemaErrors []string

func (e *schemaErrors) add(path, format string, args ...any) {
	if path == "" {
		path = "(arguments)"
	}
	*e = append(*e, path+": "+fmt.Sprintf(format, args...))
}

// validateArgs checks args against a tool's input schema and returns the
// cleaned arguments.
func validateArgs(schema map[string]any, args map[string]any) (map[string]any, error) {
	if args == nil {
		args = map[string]any{}
	}
	var errs schemaErrors
	out := validateValue(schema, args, "", &errs)
	if len(errs) > 0 {
		return nil, fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	m, _ := out.(map[string]any)
	if m == nil {
		m = map[string]any{}
	}
	return m, nil
}

func typeName(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case string:
		return "string"
	case bool:
		return "boolean"
	case json.Number, float64, int, int64:
		return "number"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	}
	return fmt.Sprintf("%T", v)
}

func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	}
	return 0, false
}

func allowsNull(s map[string]any) bool {
	if s["type"] == "null" {
		return true
	}
	if alts, ok := s["anyOf"].([]any); ok {
		for _, a := range alts {
			if am, ok := a.(map[string]any); ok && allowsNull(am) {
				return true
			}
		}
	}
	return false
}

func validateValue(s map[string]any, v any, path string, errs *schemaErrors) any {
	if alts, ok := s["anyOf"].([]any); ok {
		var first schemaErrors
		for i, a := range alts {
			am, _ := a.(map[string]any)
			var e schemaErrors
			out := validateValue(am, v, path, &e)
			if len(e) == 0 {
				return out
			}
			if i == 0 {
				first = e
			}
		}
		*errs = append(*errs, first...)
		return v
	}

	switch t, _ := s["type"].(string); t {
	case "":
		return v
	case "null":
		if v != nil {
			errs.add(path, "expected null, received %s", typeName(v))
		}
		return v
	case "string":
		str, ok := v.(string)
		if !ok {
			errs.add(path, "expected string, received %s", typeName(v))
			return v
		}
		n := utf8.RuneCountInString(str)
		if min, ok := toFloat(s["minLength"]); ok && float64(n) < min {
			errs.add(path, "must contain at least %v character(s)", min)
		}
		if max, ok := toFloat(s["maxLength"]); ok && float64(n) > max {
			errs.add(path, "must contain at most %v character(s)", max)
		}
		switch s["format"] {
		case "uuid":
			str = strings.TrimSpace(str)
			if m := prefixedUUIDRe.FindStringSubmatch(str); m != nil {
				str = m[1]
			}
			if !uuidRe.MatchString(str) {
				errs.add(path, "invalid uuid")
			}
		case "email":
			if !emailRe.MatchString(str) {
				errs.add(path, "invalid email")
			}
		}
		checkEnum(s, str, path, errs)
		return str
	case "number", "integer":
		f, ok := toFloat(v)
		if !ok {
			errs.add(path, "expected %s, received %s", t, typeName(v))
			return v
		}
		if t == "integer" && f != math.Trunc(f) {
			errs.add(path, "expected integer, received float")
		}
		if min, ok := toFloat(s["minimum"]); ok && f < min {
			errs.add(path, "must be greater than or equal to %v", min)
		}
		if min, ok := toFloat(s["exclusiveMinimum"]); ok && f <= min {
			errs.add(path, "must be greater than %v", min)
		}
		if max, ok := toFloat(s["maximum"]); ok && f > max {
			errs.add(path, "must be less than or equal to %v", max)
		}
		return v
	case "boolean":
		if _, ok := v.(bool); !ok {
			errs.add(path, "expected boolean, received %s", typeName(v))
		}
		return v
	case "array":
		arr, ok := v.([]any)
		if !ok {
			errs.add(path, "expected array, received %s", typeName(v))
			return v
		}
		if min, ok := toFloat(s["minItems"]); ok && float64(len(arr)) < min {
			errs.add(path, "must contain at least %v item(s)", min)
		}
		items, _ := s["items"].(map[string]any)
		if items == nil {
			return arr
		}
		out := make([]any, len(arr))
		for i, item := range arr {
			out[i] = validateValue(items, item, fmt.Sprintf("%s[%d]", path, i), errs)
		}
		return out
	case "object":
		obj, ok := v.(map[string]any)
		if !ok {
			errs.add(path, "expected object, received %s", typeName(v))
			return v
		}
		return validateObject(s, obj, path, errs)
	}
	return v
}

func checkEnum(s map[string]any, v string, path string, errs *schemaErrors) {
	enum, ok := s["enum"].([]any)
	if !ok {
		return
	}
	opts := make([]string, 0, len(enum))
	for _, e := range enum {
		if e == v {
			return
		}
		opts = append(opts, fmt.Sprint(e))
	}
	errs.add(path, "must be one of %s", strings.Join(opts, ", "))
}

func validateObject(s map[string]any, obj map[string]any, path string, errs *schemaErrors) map[string]any {
	props, _ := s["properties"].(map[string]any)
	required := map[string]bool{}
	if req, ok := s["required"].([]any); ok {
		for _, r := range req {
			if name, ok := r.(string); ok {
				required[name] = true
			}
		}
	}
	join := func(k string) string {
		if path == "" {
			return k
		}
		return path + "." + k
	}
	out := make(map[string]any, len(obj))
	keys := make([]string, 0, len(props))
	for k := range props {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		ps, _ := props[k].(map[string]any)
		v, present := obj[k]
		if present && v == nil && !required[k] && !allowsNull(ps) {
			present = false
		}
		if !present {
			if d, ok := ps["default"]; ok {
				out[k] = d
				continue
			}
			if required[k] {
				errs.add(join(k), "required")
			}
			continue
		}
		out[k] = validateValue(ps, v, join(k), errs)
	}
	switch ap := s["additionalProperties"].(type) {
	case bool:
		if ap {
			for k, v := range obj {
				if _, known := props[k]; !known {
					out[k] = v
				}
			}
		}
	case map[string]any:
		for k, v := range obj {
			if _, known := props[k]; !known {
				out[k] = validateValue(ap, v, join(k), errs)
			}
		}
	}
	return out
}
