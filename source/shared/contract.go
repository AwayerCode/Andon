package shared

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

var (
	topYAMLRe     = regexp.MustCompile("(?i)^```ya?ml[^\\n]*\\r?\\n([\\s\\S]*?)\\r?\\n```[ \\t]*(?:\\r?\\n|$)")
	positiveIntRe = regexp.MustCompile(`^[1-9]\d*$`)
	linkedIssueRe = regexp.MustCompile(`^#?([1-9]\d*)$`)
	commitSHARe   = regexp.MustCompile(`^[0-9a-fA-F]{7,40}$`)
)

// ExtractTopYAMLBlock extracts the fenced ```yaml block at the top of a Markdown document.
func ExtractTopYAMLBlock(markdown string) (string, bool) {
	normalized := strings.TrimPrefix(markdown, "\uFEFF")
	normalized = strings.TrimLeft(normalized, " \t\r\n")
	m := topYAMLRe.FindStringSubmatch(normalized)
	if len(m) < 2 {
		return "", false
	}
	return m[1], true
}

// ValidateYAMLContract validates that a Markdown document starts with a ```yaml block
// containing non-empty values for every key in requiredKeys.
func ValidateYAMLContract(markdown string, requiredKeys []string, kind string) (map[string]any, error) {
	block, ok := ExtractTopYAMLBlock(markdown)
	if !ok {
		return nil, fmt.Errorf("%s body is missing top ```yaml contract block (required fields: %s).", kind, strings.Join(requiredKeys, ", "))
	}

	var fields map[string]any
	if err := yaml.Unmarshal([]byte(block), &fields); err != nil {
		return nil, fmt.Errorf("failed to parse top YAML contract in %s: %w", kind, err)
	}
	if fields == nil {
		fields = map[string]any{}
	}

	var missing []string
	for _, key := range requiredKeys {
		val, exists := fields[key]
		if !exists || isEmptyValue(val) {
			missing = append(missing, key)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("%s top YAML contract has missing or empty required fields: %s.", kind, strings.Join(missing, ", "))
	}
	return fields, nil
}

func isEmptyValue(v any) bool {
	if v == nil {
		return true
	}
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x) == ""
	case []any:
		if len(x) == 0 {
			return true
		}
		for _, item := range x {
			if !isEmptyValue(item) {
				return false
			}
		}
		return true
	case map[string]any:
		return len(x) == 0
	default:
		return strings.TrimSpace(fmt.Sprint(v)) == ""
	}
}

// ExtractLinkedIssueNumber extracts a positive Issue number from the PR contract's "issue" field.
func ExtractLinkedIssueNumber(fields map[string]any) (int, bool) {
	raw, exists := fields["issue"]
	if !exists || raw == nil {
		return 0, false
	}
	s := strings.TrimSpace(fmt.Sprint(raw))
	m := linkedIssueRe.FindStringSubmatch(s)
	if len(m) < 2 {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// ParsePositiveInt parses a positive integer CLI argument (accepting optional leading '#').
func ParsePositiveInt(raw, label string) (int, error) {
	cleaned := strings.TrimPrefix(strings.TrimSpace(raw), "#")
	if !positiveIntRe.MatchString(cleaned) {
		return 0, fmt.Errorf("argument <%s> must be a positive integer, got: %q", label, raw)
	}
	return strconv.Atoi(cleaned)
}

// ParseCommitSHA validates a 7..40 character hex Git commit SHA.
func ParseCommitSHA(raw string) (string, error) {
	cleaned := strings.TrimSpace(raw)
	if !commitSHARe.MatchString(cleaned) {
		return "", fmt.Errorf("--since must be a 7-40 character hex Git commit SHA (free text is not allowed), got: %q", raw)
	}
	return cleaned, nil
}

// SplitLabels flattens repeated or comma-separated CLI --label values into trimmed non-empty labels.
func SplitLabels(raw []string) []string {
	var out []string
	for _, item := range raw {
		for _, part := range strings.Split(item, ",") {
			if p := strings.TrimSpace(part); p != "" {
				out = append(out, p)
			}
		}
	}
	return out
}
