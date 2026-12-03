// Package engine compares declared Pocket ID objects with the live server and
// makes the changes.
package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
)

// Doc is a JSON object decoded with json.Number for numbers.
type Doc = map[string]any

// hashOf returns a stable hash of a JSON value (encoding/json sorts map keys).
func hashOf(v any) string {
	b, _ := json.Marshal(v)
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func equalJSON(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

// overlay returns base with top's values on top. Objects merge key by key;
// lists of objects merge element by element (the result has top's length);
// any other value in top replaces the base value.
func overlay(base, top any) any {
	switch t := top.(type) {
	case map[string]any:
		b, _ := base.(map[string]any)
		out := make(map[string]any, len(b)+len(t))
		for k, v := range b {
			out[k] = v
		}
		for k, v := range t {
			out[k] = overlay(b[k], v)
		}
		return out
	case []any:
		b, _ := base.([]any)
		out := make([]any, len(t))
		for i, v := range t {
			if _, isObj := v.(map[string]any); isObj && i < len(b) {
				out[i] = overlay(b[i], v)
			} else {
				out[i] = v
			}
		}
		return out
	default:
		return top
	}
}

func deepCopy(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, e := range t {
			out[k] = deepCopy(e)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, e := range t {
			out[i] = deepCopy(e)
		}
		return out
	default:
		return v
	}
}

// Change is one differing field.
type Change struct {
	Path string `json:"path"`
	Old  any    `json:"old"`
	New  any    `json:"new"`
}

// diff lists the fields that differ between a and b. Objects are compared
// key by key, anything else as a whole.
func diff(prefix string, a, b any) []Change {
	am, aok := a.(map[string]any)
	bm, bok := b.(map[string]any)
	if !aok || !bok {
		if equalJSON(a, b) {
			return nil
		}
		return []Change{{Path: prefix, Old: a, New: b}}
	}
	keys := map[string]bool{}
	for k := range am {
		keys[k] = true
	}
	for k := range bm {
		keys[k] = true
	}
	sorted := make([]string, 0, len(keys))
	for k := range keys {
		sorted = append(sorted, k)
	}
	sort.Strings(sorted)
	var out []Change
	for _, k := range sorted {
		p := k
		if prefix != "" {
			p = prefix + "." + k
		}
		out = append(out, diff(p, am[k], bm[k])...)
	}
	return out
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func boolOf(v any) bool {
	b, _ := v.(bool)
	return b
}

// strings returns the string elements of a JSON list.
func stringsOf(v any) []string {
	l, _ := v.([]any)
	out := make([]string, 0, len(l))
	for _, e := range l {
		out = append(out, str(e))
	}
	return out
}

func anyList(l []string) []any {
	out := make([]any, len(l))
	for i, s := range l {
		out[i] = s
	}
	return out
}

// sortedList returns a JSON string list sorted, with null as empty.
func sortedList(v any) []any {
	l := stringsOf(v)
	slices.Sort(l)
	return anyList(l)
}

func quote(s string) string { return fmt.Sprintf("%q", s) }
