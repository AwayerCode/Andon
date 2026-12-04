package shared

import (
	"fmt"
	"runtime"
	"strconv"
	"strings"
)

// Build-time metadata injected via -ldflags "-X github.com/AwayerCode/Andon/internal/shared.<Var>=...".
var (
	Version = "dev"
	Commit  = "none"
	Date    = "unknown"
)

// VersionInfo represents structured build metadata for `andon version`.
type VersionInfo struct {
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	Date      string `json:"date"`
	GoVersion string `json:"goVersion"`
	OS        string `json:"os"`
	Arch      string `json:"arch"`
}

// SemVer represents a parsed Semantic Versioning 2.0.0 version.
type SemVer struct {
	Major      int
	Minor      int
	Patch      int
	PreRelease []string
	Build      string
}

// BuildInfo returns normalized build metadata with safe defaults when not injected via -ldflags.
func BuildInfo() VersionInfo {
	v := strings.TrimSpace(Version)
	if v == "" {
		v = "dev"
	}
	c := strings.TrimSpace(Commit)
	if c == "" {
		c = "none"
	}
	d := strings.TrimSpace(Date)
	if d == "" {
		d = "unknown"
	}
	return VersionInfo{
		Version:   v,
		Commit:    c,
		Date:      d,
		GoVersion: runtime.Version(),
		OS:        runtime.GOOS,
		Arch:      runtime.GOARCH,
	}
}

// String renders VersionInfo in a concise single-line human-readable format.
func (v VersionInfo) String() string {
	return fmt.Sprintf("andon %s (commit: %s, date: %s, %s %s/%s)", v.Version, v.Commit, v.Date, v.GoVersion, v.OS, v.Arch)
}

// ParseSemVer parses a SemVer 2.0.0 string with an optional leading "v" prefix.
func ParseSemVer(raw string) (SemVer, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return SemVer{}, fmt.Errorf("版本号不能为空")
	}
	s = strings.TrimPrefix(s, "v")
	if s == "" {
		return SemVer{}, fmt.Errorf("版本号 %q 缺少主/次/修订号", raw)
	}

	var build string
	if coreAndPre, buildPart, hasBuild := strings.Cut(s, "+"); hasBuild {
		if err := validateBuildMetadata(buildPart); err != nil {
			return SemVer{}, fmt.Errorf("版本号 %q 构建元数据非法: %w", raw, err)
		}
		build = buildPart
		s = coreAndPre
	}

	var pre []string
	if corePart, prePart, hasPre := strings.Cut(s, "-"); hasPre {
		parsedPre, err := parsePreRelease(prePart)
		if err != nil {
			return SemVer{}, fmt.Errorf("版本号 %q 预发布标识非法: %w", raw, err)
		}
		pre = parsedPre
		s = corePart
	}

	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return SemVer{}, fmt.Errorf("版本号 %q 必须为 MAJOR.MINOR.PATCH 格式", raw)
	}

	major, err := parseCoreNumber(parts[0])
	if err != nil {
		return SemVer{}, fmt.Errorf("版本号 %q 主版本号非法: %w", raw, err)
	}
	minor, err := parseCoreNumber(parts[1])
	if err != nil {
		return SemVer{}, fmt.Errorf("版本号 %q 次版本号非法: %w", raw, err)
	}
	patch, err := parseCoreNumber(parts[2])
	if err != nil {
		return SemVer{}, fmt.Errorf("版本号 %q 修订号非法: %w", raw, err)
	}

	return SemVer{
		Major:      major,
		Minor:      minor,
		Patch:      patch,
		PreRelease: pre,
		Build:      build,
	}, nil
}

// CompareSemVer compares two SemVer 2.0.0 versions, returning -1 if a < b, 0 if a == b, or +1 if a > b.
// Build metadata is ignored for precedence per SemVer 2.0.0.
func CompareSemVer(a, b SemVer) int {
	if a.Major != b.Major {
		return cmpInt(a.Major, b.Major)
	}
	if a.Minor != b.Minor {
		return cmpInt(a.Minor, b.Minor)
	}
	if a.Patch != b.Patch {
		return cmpInt(a.Patch, b.Patch)
	}

	aPreLen, bPreLen := len(a.PreRelease), len(b.PreRelease)
	if aPreLen == 0 && bPreLen == 0 {
		return 0
	}
	if aPreLen == 0 {
		return 1
	}
	if bPreLen == 0 {
		return -1
	}

	limit := aPreLen
	if bPreLen < limit {
		limit = bPreLen
	}
	for i := 0; i < limit; i++ {
		ai, bi := a.PreRelease[i], b.PreRelease[i]
		if ai == bi {
			continue
		}
		aNum, bNum := isASCIIDigits(ai), isASCIIDigits(bi)
		switch {
		case aNum && bNum:
			if len(ai) != len(bi) {
				return cmpInt(len(ai), len(bi))
			}
			if ai < bi {
				return -1
			}
			return 1
		case aNum:
			return -1
		case bNum:
			return 1
		default:
			if ai < bi {
				return -1
			}
			return 1
		}
	}
	return cmpInt(aPreLen, bPreLen)
}

// CheckMinVersion validates minRequired as SemVer 2.0.0 and checks whether current satisfies it.
// An empty minRequired skips the check. An empty or "dev" (case-insensitive) current version
// is allowed after minRequired format validation succeeds.
func CheckMinVersion(current, minRequired string) error {
	minTrimmed := strings.TrimSpace(minRequired)
	if minTrimmed == "" {
		return nil
	}
	minVer, err := ParseSemVer(minTrimmed)
	if err != nil {
		return fmt.Errorf("andon.yaml 的 minVersion 格式非法（需符合 SemVer 2.0.0，如 \"0.5.0\" 或 \"v0.5.0\"）: %w", err)
	}

	curTrimmed := strings.TrimSpace(current)
	if curTrimmed == "" || strings.EqualFold(curTrimmed, "dev") {
		return nil
	}
	curVer, err := ParseSemVer(curTrimmed)
	if err != nil {
		return fmt.Errorf("当前 andon 版本 (%s) 非法，无法校验 andon.yaml 要求的最低版本 (%s): %w", curTrimmed, minTrimmed, err)
	}
	if CompareSemVer(curVer, minVer) < 0 {
		return fmt.Errorf("当前 andon 版本 (%s) 低于 andon.yaml 要求的最低版本 (%s)，请升级 andon CLI 后重试", curTrimmed, minTrimmed)
	}
	return nil
}

func parseCoreNumber(part string) (int, error) {
	if part == "" || !isASCIIDigits(part) {
		return 0, fmt.Errorf("必须是十进制非负整数，收到 %q", part)
	}
	if len(part) > 1 && part[0] == '0' {
		return 0, fmt.Errorf("不允许前导零，收到 %q", part)
	}
	n, err := strconv.Atoi(part)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("整数溢出或非法，收到 %q", part)
	}
	return n, nil
}

func parsePreRelease(raw string) ([]string, error) {
	if raw == "" {
		return nil, fmt.Errorf("不能为空")
	}
	ids := strings.Split(raw, ".")
	for _, id := range ids {
		if id == "" {
			return nil, fmt.Errorf("包含空标识符")
		}
		if !isSemVerIdent(id) {
			return nil, fmt.Errorf("标识符 %q 包含非法字符", id)
		}
		if isASCIIDigits(id) && len(id) > 1 && id[0] == '0' {
			return nil, fmt.Errorf("数字标识符 %q 不允许前导零", id)
		}
	}
	return ids, nil
}

func validateBuildMetadata(raw string) error {
	if raw == "" {
		return fmt.Errorf("不能为空")
	}
	for _, id := range strings.Split(raw, ".") {
		if id == "" {
			return fmt.Errorf("包含空标识符")
		}
		if !isSemVerIdent(id) {
			return fmt.Errorf("标识符 %q 包含非法字符", id)
		}
	}
	return nil
}

func isASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isSemVerIdent(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '-') {
			return false
		}
	}
	return true
}

func cmpInt(a, b int) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}
