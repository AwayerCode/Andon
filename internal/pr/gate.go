package pr

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
)

type ReviewCommit struct {
	OID string `json:"oid"`
}

type ReviewRecord struct {
	State       string        `json:"state"`
	Body        string        `json:"body"`
	SubmittedAt string        `json:"submittedAt"`
	CreatedAt   string        `json:"createdAt"`
	Commit      *ReviewCommit `json:"commit"`
}

type StatusCheckRecord struct {
	TypeName   string `json:"__typename"`
	Name       string `json:"name"`
	Context    string `json:"context"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	State      string `json:"state"`
}

var (
	standaloneVerdictRe = regexp.MustCompile(`(?i)^(?:#{1,6}\s*|[-*]\s*)*(?:\*{1,2})?` + "`?" + `(APPROVE|REQUEST_CHANGES)` + "`?" + `(?:\*{1,2})?\s*$`)
	labeledVerdictRe    = regexp.MustCompile(`(?i)^(?:#{1,6}\s*|[-*]\s*)*(?:\*{1,2})?(?:验收结论|审查结论|结论|verdict|decision)(?:\*{1,2})?\s*[:：]\s*(?:\*{1,2})?\s*(?:\*{1,2})?` + "`?" + `(APPROVE|REQUEST_CHANGES)` + "`?" + `(?:\*{1,2})?(?:\s*[（(][^）)\r\n]*[）)])?\s*[。.]?\s*$`)
)

func parseFenceMarker(trimmed string) (byte, int, bool) {
	if len(trimmed) < 3 {
		return 0, 0, false
	}
	ch := trimmed[0]
	if ch != '`' && ch != '~' {
		return 0, 0, false
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == ch {
		n++
	}
	if n < 3 {
		return 0, 0, false
	}
	return ch, n, true
}

// ExtractStructuredVerdict extracts an explicit APPROVE or REQUEST_CHANGES verdict line from a review body,
// ignoring fenced code blocks, Markdown blockquotes, and casual prose mentions.
func ExtractStructuredVerdict(body string) string {
	verdict := ""
	var (
		inFence     bool
		fenceChar   byte
		fenceLength int
	)

	for _, rawLine := range strings.Split(body, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		if ch, n, ok := parseFenceMarker(line); ok {
			if !inFence {
				inFence = true
				fenceChar = ch
				fenceLength = n
			} else if ch == fenceChar && n >= fenceLength && strings.TrimSpace(line[n:]) == "" {
				inFence = false
			}
			continue
		}
		if inFence || strings.HasPrefix(line, ">") {
			continue
		}
		if m := standaloneVerdictRe.FindStringSubmatch(line); len(m) >= 2 {
			verdict = strings.ToUpper(m[1])
			continue
		}
		if m := labeledVerdictRe.FindStringSubmatch(line); len(m) >= 2 {
			verdict = strings.ToUpper(m[1])
		}
	}
	return verdict
}

type CICheckResult struct {
	OK      bool
	Passed  []string
	Pending []string
	Failed  []string
	Reason  string
}

func EvaluateCIChecks(checks []StatusCheckRecord) CICheckResult {
	res := CICheckResult{OK: true}
	if len(checks) == 0 {
		return res
	}
	passing := map[string]bool{"SUCCESS": true, "NEUTRAL": true, "SKIPPED": true}
	for _, chk := range checks {
		label := chk.Name
		if label == "" {
			label = chk.Context
		}
		if label == "" {
			label = "unknown-check"
		}
		if chk.TypeName == "StatusContext" || (chk.Status == "" && chk.State != "") {
			st := strings.ToUpper(chk.State)
			switch st {
			case "SUCCESS":
				res.Passed = append(res.Passed, fmt.Sprintf("%s(SUCCESS)", label))
			case "PENDING", "EXPECTED":
				res.Pending = append(res.Pending, fmt.Sprintf("%s(%s)", label, st))
			default:
				if st == "" {
					st = "UNKNOWN"
				}
				res.Failed = append(res.Failed, fmt.Sprintf("%s(%s)", label, st))
			}
			continue
		}
		status := strings.ToUpper(chk.Status)
		conclusion := strings.ToUpper(chk.Conclusion)
		if status != "COMPLETED" {
			if status == "" {
				status = "PENDING"
			}
			res.Pending = append(res.Pending, fmt.Sprintf("%s(%s)", label, status))
		} else if !passing[conclusion] {
			if conclusion == "" {
				conclusion = "FAILED"
			}
			res.Failed = append(res.Failed, fmt.Sprintf("%s(%s)", label, conclusion))
		} else {
			res.Passed = append(res.Passed, fmt.Sprintf("%s(%s)", label, conclusion))
		}
	}
	if len(res.Failed) > 0 {
		res.OK = false
		res.Reason = "存在失败的 CI 检查: " + strings.Join(res.Failed, ", ")
	} else if len(res.Pending) > 0 {
		res.OK = false
		res.Reason = "存在未完成的 CI 检查: " + strings.Join(res.Pending, ", ")
	}
	return res
}

func FormatCIChecksSummary(checks []StatusCheckRecord) string {
	if len(checks) == 0 {
		return "暂无 CI 检查记录"
	}
	res := EvaluateCIChecks(checks)
	var parts []string
	if len(res.Passed) > 0 {
		parts = append(parts, fmt.Sprintf("已通过(%d): %s", len(res.Passed), strings.Join(res.Passed, ", ")))
	}
	if len(res.Pending) > 0 {
		parts = append(parts, fmt.Sprintf("进行中(%d): %s", len(res.Pending), strings.Join(res.Pending, ", ")))
	}
	if len(res.Failed) > 0 {
		parts = append(parts, fmt.Sprintf("失败(%d): %s", len(res.Failed), strings.Join(res.Failed, ", ")))
	}
	return strings.Join(parts, " | ")
}

type ReviewTimelineEntry struct {
	Time       int64
	Verdict    string
	CommitOID  string
	Body       string
	FromReview bool
}

func parseRecordTime(item ReviewRecord) int64 {
	rawTime := item.SubmittedAt
	if rawTime == "" {
		rawTime = item.CreatedAt
	}
	if rawTime == "" {
		return 0
	}
	parsed, err := time.Parse(time.RFC3339, rawTime)
	if err != nil {
		return 0
	}
	return parsed.UnixNano()
}

func BuildReviewTimeline(reviews, comments []ReviewRecord) []ReviewTimelineEntry {
	var timeline []ReviewTimelineEntry

	for _, item := range reviews {
		ts := parseRecordTime(item)
		oid := ""
		if item.Commit != nil {
			oid = strings.TrimSpace(item.Commit.OID)
		}
		body := strings.TrimSpace(item.Body)
		switch strings.ToUpper(strings.TrimSpace(item.State)) {
		case "APPROVED":
			timeline = append(timeline, ReviewTimelineEntry{Time: ts, Verdict: "APPROVE", CommitOID: oid, Body: body, FromReview: true})
		case "CHANGES_REQUESTED":
			timeline = append(timeline, ReviewTimelineEntry{Time: ts, Verdict: "REQUEST_CHANGES", CommitOID: oid, Body: body, FromReview: true})
		case "COMMENTED":
			if v := ExtractStructuredVerdict(body); v != "" {
				timeline = append(timeline, ReviewTimelineEntry{Time: ts, Verdict: v, CommitOID: oid, Body: body, FromReview: true})
			}
			// DISMISSED / PENDING 等非有效评审态一律忽略
		}
	}

	// 普通 PR 评论无 commit.oid：绝不接受来自 comments 的 APPROVE，但保留显式 REQUEST_CHANGES 以保守拦截
	for _, item := range comments {
		body := strings.TrimSpace(item.Body)
		if ExtractStructuredVerdict(body) == "REQUEST_CHANGES" {
			timeline = append(timeline, ReviewTimelineEntry{
				Time:       parseRecordTime(item),
				Verdict:    "REQUEST_CHANGES",
				Body:       body,
				FromReview: false,
			})
		}
	}

	sort.SliceStable(timeline, func(i, j int) bool {
		return timeline[i].Time < timeline[j].Time
	})
	return timeline
}

func EvaluateReviewApproval(headRefOID, reviewDecision string, reviews, comments []ReviewRecord) (bool, string) {
	if strings.EqualFold(strings.TrimSpace(reviewDecision), "CHANGES_REQUESTED") {
		return false, "GitHub reviewDecision 为 CHANGES_REQUESTED"
	}
	timeline := BuildReviewTimeline(reviews, comments)
	if len(timeline) == 0 {
		return false, "未找到独立验收的结构化 APPROVE 结论（请先执行 andon task review 生成审查任务包，并通过 gh pr review 发表评审）"
	}
	latest := timeline[len(timeline)-1]
	if latest.Verdict != "APPROVE" {
		return false, "最新一条验收评审结论为 REQUEST_CHANGES，请修复并重新干净复审"
	}
	if !latest.FromReview {
		return false, "APPROVE 结论必须通过 gh pr review 发表，不能仅使用普通 PR 评论"
	}
	headRefOID = strings.TrimSpace(headRefOID)
	if headRefOID != "" {
		if latest.CommitOID == "" {
			return false, "最新 APPROVE 缺少绑定提交记录（commit.oid），请通过 gh pr review 发表评审"
		}
		if latest.CommitOID != headRefOID {
			shortOld := latest.CommitOID
			if len(shortOld) > 8 {
				shortOld = shortOld[:8]
			}
			shortHead := headRefOID
			if len(shortHead) > 8 {
				shortHead = shortHead[:8]
			}
			return false, fmt.Sprintf("最新 APPROVE 针对旧提交 %s，当前 HEAD 为 %s，请执行增量复审", shortOld, shortHead)
		}
	}
	return true, ""
}
