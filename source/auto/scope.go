package auto

import (
	"fmt"
	"path"
	"strings"
)

// ExtractScope parses the `scope` field from an Issue's top YAML contract into normalized paths.
func ExtractScope(fields map[string]any) []string {
	if fields == nil {
		return nil
	}
	raw, ok := fields["scope"]
	if !ok || raw == nil {
		return nil
	}

	var items []string
	switch v := raw.(type) {
	case string:
		items = []string{v}
	case []string:
		items = v
	case []any:
		items = make([]string, 0, len(v))
		for _, elem := range v {
			if elem == nil {
				continue
			}
			items = append(items, fmt.Sprint(elem))
		}
	default:
		items = []string{fmt.Sprint(v)}
	}

	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, rawPath := range items {
		norm := NormalizeScopePath(rawPath)
		if norm == "" {
			continue
		}
		if _, dup := seen[norm]; dup {
			continue
		}
		seen[norm] = struct{}{}
		out = append(out, norm)
	}
	return out
}

// NormalizeScopePath canonicalizes a repository-relative scope pattern for prefix conflict detection.
// Repo-wide wildcards normalize to ".".
func NormalizeScopePath(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "\\", "/")
	for strings.HasPrefix(s, "./") {
		s = strings.TrimPrefix(s, "./")
	}
	s = strings.TrimPrefix(s, "/")

	// Iteratively strip trailing glob suffixes so `source/**` and `source/...` normalize to `source`.
	for {
		switch {
		case strings.HasSuffix(s, "/**"):
			s = strings.TrimSuffix(s, "/**")
		case strings.HasSuffix(s, "/*"):
			s = strings.TrimSuffix(s, "/*")
		case strings.HasSuffix(s, "/..."):
			s = strings.TrimSuffix(s, "/...")
		case strings.HasSuffix(s, "/"):
			s = strings.TrimSuffix(s, "/")
		default:
			goto doneStrip
		}
	}
doneStrip:
	s = strings.TrimSpace(s)
	if s == "" || s == "." || s == "*" || s == "**" || s == "..." {
		return "."
	}
	cleaned := path.Clean(s)
	if cleaned == "." || cleaned == "/" {
		return "."
	}
	return cleaned
}

// ScopesConflict reports whether two normalized scope lists overlap and therefore
// must not run concurrently against the same target branch.
// Empty scopes conservatively conflict so unscoped tasks never race.
func ScopesConflict(a, b []string) bool {
	if len(a) == 0 || len(b) == 0 {
		return true
	}
	for _, pa := range a {
		na := NormalizeScopePath(pa)
		if na == "" || na == "." {
			return true
		}
		for _, pb := range b {
			nb := NormalizeScopePath(pb)
			if nb == "" || nb == "." {
				return true
			}
			if na == nb || strings.HasPrefix(nb, na+"/") || strings.HasPrefix(na, nb+"/") {
				return true
			}
		}
	}
	return false
}
