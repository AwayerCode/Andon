package hook

import (
	"os"
	"strconv"
	"strings"
)

const (
	// EnvAndonRole carries the explicit execution role injected by `andon loop <role>`
	// or an external orchestrator. Unset or empty resolves to RoleOperator.
	EnvAndonRole = "ANDON_ROLE"
	// EnvAndonIssue optionally carries the bound GitHub Issue number injected by
	// `andon loop <role>` (used to scope RoleDesign escalation to status::block,
	// with transitional status::human compatibility until #154).
	EnvAndonIssue = "ANDON_ISSUE"
)

// Role represents the explicit execution role of the current session.
type Role string

const (
	RoleOperator       Role = "operator"
	RoleDesign         Role = "design"
	RoleImplement      Role = "implement"
	RoleVerifyIsolated Role = "verify-isolated"
	RoleVerifyReadonly Role = "verify-readonly"
)

// ParseRole resolves an explicit ANDON_ROLE value (trimmed, lowercase):
//   - empty / unset            -> RoleOperator (interactive human session default)
//   - design                   -> RoleDesign
//   - implement                -> RoleImplement
//   - verify | verify-readonly -> RoleVerifyReadonly
//   - verify-isolated          -> RoleVerifyIsolated
//   - any unknown non-empty    -> fail closed to least-privilege RoleVerifyReadonly
func ParseRole(raw string) Role {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return RoleOperator
	case "design":
		return RoleDesign
	case "implement":
		return RoleImplement
	case "verify", "verify-readonly":
		return RoleVerifyReadonly
	case "verify-isolated":
		return RoleVerifyIsolated
	default:
		return RoleVerifyReadonly
	}
}

// DetectRole resolves the active session role strictly from ANDON_ROLE.
// Payload metadata (such as cwd) is never inspected for role guessing.
func DetectRole(_ Payload) Role {
	return ParseRole(os.Getenv(EnvAndonRole))
}

func detectBoundIssue() int {
	raw := strings.TrimSpace(os.Getenv(EnvAndonIssue))
	if raw == "" {
		return 0
	}
	raw = strings.TrimPrefix(raw, "#")
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}
