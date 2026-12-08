package tests

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AwayerCode/Andon/source/github"
	"github.com/AwayerCode/Andon/source/shared"
)

func TestDataLabels_ConstantsSpecsAndParsing(t *testing.T) {
	wantStatuses := []string{
		"status::design",
		"status::implement",
		"status::verify",
		"status::done",
		"status::human",
	}
	wantRoles := []string{"design", "implement", "verify"}
	wantClaims := []string{"claim::design", "claim::implement", "claim::verify"}

	if !reflect.DeepEqual(github.StatusLabels, wantStatuses) {
		t.Fatalf("StatusLabels = %v, want %v", github.StatusLabels, wantStatuses)
	}
	if !reflect.DeepEqual(github.ClaimRoles, wantRoles) {
		t.Fatalf("ClaimRoles = %v, want %v", github.ClaimRoles, wantRoles)
	}
	if !reflect.DeepEqual(github.ClaimLabels, wantClaims) {
		t.Fatalf("ClaimLabels = %v, want %v", github.ClaimLabels, wantClaims)
	}

	for _, l := range append(slices.Clone(wantStatuses), wantClaims...) {
		spec, ok := github.DataLabelSpec(l)
		if !ok || spec.Name != l || spec.Color == "" || spec.Description == "" {
			t.Fatalf("expected valid DataLabelSpec for %q, got (%+v, %v)", l, spec, ok)
		}
		if !github.IsDataLabel(l) {
			t.Fatalf("expected IsDataLabel(%q) == true", l)
		}
	}
	if _, ok := github.DataLabelSpec("status::unknown"); ok {
		t.Fatal("status::unknown must not have a DataLabelSpec")
	}
	if _, ok := github.DataLabelSpec("claim::human"); ok {
		t.Fatal("claim::human must not have a DataLabelSpec")
	}

	// Non-data labels
	nonData := github.ParseDataLabels([]string{"bug", "area:cli"})
	if nonData.HasAny() || nonData.Valid() || nonData.ValidationError() != "" {
		t.Fatalf("unexpected parse for non-data labels: %+v", nonData)
	}

	// Valid combinations (with case normalization)
	validCases := []struct {
		labels     []string
		wantStatus string
		wantClaim  string
		wantRole   string
	}{
		{[]string{"status::design"}, github.LabelStatusDesign, "", ""},
		{[]string{"STATUS::DESIGN", "CLAIM::DESIGN", "area:cli"}, github.LabelStatusDesign, github.LabelClaimDesign, github.RoleDesign},
		{[]string{"status::implement", "claim::implement"}, github.LabelStatusImplement, github.LabelClaimImplement, github.RoleImplement},
		{[]string{"status::verify", "claim::verify"}, github.LabelStatusVerify, github.LabelClaimVerify, github.RoleVerify},
		{[]string{"status::done"}, github.LabelStatusDone, "", ""},
		{[]string{"status::human"}, github.LabelStatusHuman, "", ""},
	}
	for _, tc := range validCases {
		parsed := github.ParseDataLabels(tc.labels)
		if !parsed.HasAny() || !parsed.Valid() || parsed.ValidationError() != "" {
			t.Fatalf("expected valid ParseDataLabels(%v), got %+v (err=%q)", tc.labels, parsed, parsed.ValidationError())
		}
		if parsed.Status != tc.wantStatus || parsed.Claim != tc.wantClaim || parsed.ClaimRole != tc.wantRole {
			t.Fatalf("ParseDataLabels(%v) = (%q, %q, %q), want (%q, %q, %q)",
				tc.labels, parsed.Status, parsed.Claim, parsed.ClaimRole, tc.wantStatus, tc.wantClaim, tc.wantRole)
		}
	}

	// Invalid / integrity error cases
	invalidCases := []struct {
		name        string
		labels      []string
		wantErrPart string
	}{
		{"missing_status", []string{"claim::implement"}, "missing status::*"},
		{"conflicting_statuses", []string{"status::design", "status::implement"}, "conflicting status::*"},
		{"conflicting_claims", []string{"status::implement", "claim::implement", "claim::verify"}, "conflicting claim::*"},
		{"unknown_status", []string{"status::bogus"}, "unknown data label"},
		{"unknown_claim", []string{"status::implement", "claim::bogus"}, "unknown data label"},
		{"done_with_claim", []string{"status::done", "claim::verify"}, "cannot coexist"},
		{"human_with_claim", []string{"status::human", "claim::implement"}, "cannot coexist"},
		{"mismatched_claim_role", []string{"status::implement", "claim::verify"}, "mismatched claim label"},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			parsed := github.ParseDataLabels(tc.labels)
			if !parsed.HasAny() || parsed.Valid() {
				t.Fatalf("expected invalid DataLabelState for %v, got %+v", tc.labels, parsed)
			}
			if !strings.Contains(parsed.ValidationError(), tc.wantErrPart) {
				t.Fatalf("ValidationError(%v) = %q, want substring %q", tc.labels, parsed.ValidationError(), tc.wantErrPart)
			}
		})
	}
}

func TestDataLabels_ValidateStatusTransitionMatrix(t *testing.T) {
	legal := map[[2]string]bool{
		{"", github.LabelStatusDesign}:                           true,
		{"", github.LabelStatusImplement}:                        true,
		{"", github.LabelStatusHuman}:                            true,
		{github.LabelStatusDesign, github.LabelStatusDesign}:     true,
		{github.LabelStatusDesign, github.LabelStatusImplement}:  true,
		{github.LabelStatusDesign, github.LabelStatusHuman}:      true,
		{github.LabelStatusImplement, github.LabelStatusImplement}: true,
		{github.LabelStatusImplement, github.LabelStatusVerify}:  true,
		{github.LabelStatusImplement, github.LabelStatusHuman}:   true,
		{github.LabelStatusVerify, github.LabelStatusVerify}:     true,
		{github.LabelStatusVerify, github.LabelStatusImplement}:  true,
		{github.LabelStatusVerify, github.LabelStatusDone}:       true,
		{github.LabelStatusVerify, github.LabelStatusHuman}:      true,
		{github.LabelStatusHuman, github.LabelStatusHuman}:       true,
		{github.LabelStatusHuman, github.LabelStatusDesign}:      true,
		{github.LabelStatusHuman, github.LabelStatusImplement}:   true,
		{github.LabelStatusDone, github.LabelStatusDone}:         true,
	}

	sources := append([]string{""}, github.StatusLabels...)
	for _, from := range sources {
		for _, to := range github.StatusLabels {
			err := github.ValidateStatusTransition(from, to)
			wantOK := legal[[2]string{from, to}]
			if wantOK && err != nil {
				t.Fatalf("expected legal transition %q -> %q, got error: %v", from, to, err)
			}
			if !wantOK && err == nil {
				t.Fatalf("expected illegal transition %q -> %q to fail", from, to)
			}
		}
	}

	if err := github.ValidateStatusTransition("status::bogus", github.LabelStatusImplement); err == nil {
		t.Fatal("expected invalid source status to fail")
	}
	if err := github.ValidateStatusTransition(github.LabelStatusDesign, "status::bogus"); err == nil {
		t.Fatal("expected invalid target status to fail")
	}
}

func TestDataLabels_TransitionEscalateAndRecover(t *testing.T) {
	_, cfg := setupTestRepo(t)

	var (
		mu             sync.Mutex
		labels         = []string{"status::design", "claim::design", "area:github"}
		comments       []string
		ghCalls        []string
		missingOnce    bool
	)

	restore := shared.SetCommandExecutor(func(_ context.Context, _, stdin, name string, args ...string) (string, string, error) {
		cmdStr := name + " " + strings.Join(args, " ")
		mu.Lock()
		defer mu.Unlock()
		ghCalls = append(ghCalls, cmdStr)

		if name == "gh" && len(args) >= 2 {
			switch args[0] + " " + args[1] {
			case "issue view":
				var lblObjs []map[string]string
				for _, l := range labels {
					lblObjs = append(lblObjs, map[string]string{"name": l})
				}
				raw, _ := json.Marshal(map[string]any{"number": 133, "labels": lblObjs})
				return string(raw), "", nil
			case "issue comment":
				comments = append(comments, stdin)
				return "", "", nil
			case "label create":
				return "", "", nil
			case "issue edit":
				if missingOnce {
					missingOnce = false
					return "", "could not add label: 'status::implement' not found", errors.New("422 label not found")
				}
				for i := 0; i < len(args); i++ {
					if args[i] == "--remove-label" && i+1 < len(args) {
						rem := args[i+1]
						filtered := labels[:0]
						for _, cur := range labels {
							if !strings.EqualFold(cur, rem) {
								filtered = append(filtered, cur)
							}
						}
						labels = filtered
					}
					if args[i] == "--add-label" && i+1 < len(args) {
						add := args[i+1]
						if !slices.ContainsFunc(labels, func(s string) bool { return strings.EqualFold(s, add) }) {
							labels = append(labels, add)
						}
					}
				}
				return "", "", nil
			}
		}
		return "", "", errors.New("unexpected command: " + cmdStr)
	})
	defer restore()

	// 1. Illegal transition design -> done rejected before any write.
	if _, err := github.TransitionStatus(context.Background(), cfg, 133, github.LabelStatusDone, true); err == nil {
		t.Fatal("expected design -> done to fail")
	}

	// 2. Legal transition design -> implement with missing-label auto-create + claim clearing.
	missingOnce = true
	plan, err := github.TransitionStatus(context.Background(), cfg, 133, github.LabelStatusImplement, true)
	if err != nil {
		t.Fatalf("TransitionStatus design->implement failed: %v", err)
	}
	if plan.Status != github.LabelStatusImplement || !slices.Contains(labels, github.LabelStatusImplement) || slices.Contains(labels, github.LabelClaimDesign) {
		t.Fatalf("unexpected labels after design->implement: labels=%v plan=%+v", labels, plan)
	}
	if !slices.Contains(labels, "area:github") {
		t.Fatalf("non-data label area:github must be preserved, got %v", labels)
	}

	// 3. EscalateToHuman posts escalation comment, removes claim::*, sets status::human.
	labels = append(labels, github.LabelClaimImplement)
	if err := github.EscalateToHuman(context.Background(), cfg, 133, "rework limit reached"); err != nil {
		t.Fatalf("EscalateToHuman failed: %v", err)
	}
	if !slices.Contains(labels, github.LabelStatusHuman) || slices.Contains(labels, github.LabelClaimImplement) || slices.Contains(labels, github.LabelStatusImplement) {
		t.Fatalf("unexpected labels after EscalateToHuman: %v", labels)
	}
	if len(comments) != 1 || !strings.Contains(comments[0], "<!-- andon:escalate ") || !strings.Contains(comments[0], "rework limit reached") {
		t.Fatalf("expected structured escalation comment, got: %v", comments)
	}

	// 4. RecoverFromHuman rejects invalid target (status::verify) without posting comment.
	if err := github.RecoverFromHuman(context.Background(), cfg, 133, github.LabelStatusVerify); err == nil {
		t.Fatal("expected RecoverFromHuman to reject status::verify")
	}
	if len(comments) != 1 {
		t.Fatalf("invalid RecoverFromHuman must not post comment, got %d comments", len(comments))
	}

	// 5. RecoverFromHuman moves status::human -> status::implement and posts recovery anchor comment.
	if err := github.RecoverFromHuman(context.Background(), cfg, 133, github.LabelStatusImplement); err != nil {
		t.Fatalf("RecoverFromHuman failed: %v", err)
	}
	if !slices.Contains(labels, github.LabelStatusImplement) || slices.Contains(labels, github.LabelStatusHuman) {
		t.Fatalf("unexpected labels after RecoverFromHuman: %v", labels)
	}
	if len(comments) != 2 {
		t.Fatalf("expected recovery anchor comment, got %d comments", len(comments))
	}
	recMarker, ok := github.ParseRecoveryMarker(comments[1])
	if !ok || recMarker.TargetStatus != github.LabelStatusImplement {
		t.Fatalf("expected parseable recovery marker targeting status::implement, got (%+v, %v) from %q", recMarker, ok, comments[1])
	}

	// 6. RecoverFromHuman fails if issue is not currently status::human.
	if err := github.RecoverFromHuman(context.Background(), cfg, 133, github.LabelStatusDesign); err == nil {
		t.Fatal("expected RecoverFromHuman on non-human issue to fail")
	}

	// 7. Transition to status::done automatically clears claim::verify even if clearClaim=false.
	labels = []string{github.LabelStatusVerify, github.LabelClaimVerify, "area:github"}
	if _, err := github.TransitionStatus(context.Background(), cfg, 133, github.LabelStatusDone, false); err != nil {
		t.Fatalf("TransitionStatus verify->done failed: %v", err)
	}
	if !slices.Contains(labels, github.LabelStatusDone) || slices.Contains(labels, github.LabelClaimVerify) {
		t.Fatalf("expected status::done to clear claim::verify automatically, got %v", labels)
	}

	// 8. EscalateToHuman on terminal status::done fails BEFORE posting any comment.
	prevComments := len(comments)
	if err := github.EscalateToHuman(context.Background(), cfg, 133, "cannot escalate done"); err == nil {
		t.Fatal("expected EscalateToHuman on status::done to fail")
	}
	if len(comments) != prevComments {
		t.Fatalf("failed EscalateToHuman must not post comment, got %d -> %d", prevComments, len(comments))
	}
}

func TestDataLabels_ClaimMarkers_ArbitrateAndStaleness(t *testing.T) {
	base := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	timeout := 30 * time.Minute

	// 1. Marker round-trip and fenced/quoted immunity.
	cmStr := github.FormatClaimMarker("implement", "worker-1", "status::implement", base)
	cm, ok := github.ParseClaimMarker(cmStr)
	if !ok || cm.Role != "implement" || cm.WorkerID != "worker-1" || cm.Status != github.LabelStatusImplement || !cm.Timestamp.Equal(base) {
		t.Fatalf("ParseClaimMarker round-trip failed: (%+v, %v) from %q", cm, ok, cmStr)
	}
	if _, ok := github.ParseClaimMarker("```\n" + cmStr + "\n```\n> " + cmStr); ok {
		t.Fatal("fenced and blockquoted claim markers must be ignored")
	}

	rmStr := github.FormatReleaseMarker("implement", "worker-1", github.ReleaseReasonStaleReclaim, base)
	rm, ok := github.ParseReleaseMarker(rmStr)
	if !ok || rm.Role != "implement" || rm.WorkerID != "worker-1" || rm.Reason != github.ReleaseReasonStaleReclaim {
		t.Fatalf("ParseReleaseMarker round-trip failed: (%+v, %v)", rm, ok)
	}

	// 2. Tied timestamps break deterministically by timeline order (earliest wins).
	tiedComments := []github.ReviewRecord{
		{Body: github.FormatClaimMarker("implement", "worker-a", "status::implement", base), CreatedAt: base.Format(time.RFC3339)},
		{Body: github.FormatClaimMarker("implement", "worker-b", "status::implement", base), CreatedAt: base.Format(time.RFC3339)},
	}
	winner, ok := github.ArbitrateClaimWinner(tiedComments, "implement", base.Add(1*time.Minute), timeout)
	if !ok || winner.WorkerID != "worker-a" {
		t.Fatalf("expected worker-a to win tied timestamp arbitration, got (%+v, %v)", winner, ok)
	}

	// 3. Concurrent stale-reclaim split-brain prevention:
	// W0 expired (2h old). W1 posts stale-reclaim(W0) + claim(W1).
	// W2 concurrently observed expired W0 and posts stale-reclaim(W0) + claim(W2) AFTER W1's claim!
	// Because stale-reclaim(W0) is scoped strictly to W0, W1 MUST remain the sole winner.
	t0 := base.Add(-2 * time.Hour)
	t1 := base.Add(-2 * time.Minute)
	t2 := base.Add(-1 * time.Minute)
	splitBrainTimeline := []github.ReviewRecord{
		{Body: github.FormatClaimMarker("implement", "W0", "status::implement", t0), CreatedAt: t0.Format(time.RFC3339)},
		{Body: github.FormatReleaseMarker("implement", "W0", github.ReleaseReasonStaleReclaim, t1), CreatedAt: t1.Format(time.RFC3339)},
		{Body: github.FormatClaimMarker("implement", "W1", "status::implement", t1), CreatedAt: t1.Format(time.RFC3339)},
		{Body: github.FormatReleaseMarker("implement", "W0", github.ReleaseReasonStaleReclaim, t2), CreatedAt: t2.Format(time.RFC3339)},
		{Body: github.FormatClaimMarker("implement", "W2", "status::implement", t2), CreatedAt: t2.Format(time.RFC3339)},
	}
	winner, ok = github.ArbitrateClaimWinner(splitBrainTimeline, "implement", base, timeout)
	if !ok || winner.WorkerID != "W1" {
		t.Fatalf("split-brain test: W1 MUST remain sole winner after W2's late stale-reclaim(W0), got (%+v, %v)", winner, ok)
	}
	if github.IsClaimStale(splitBrainTimeline, base, timeout) {
		t.Fatal("split-brain timeline with fresh W1 must NOT be considered stale")
	}

	// 4. Stale expiry boundary (>= staleTimeout) and orphan detection.
	if !github.IsClaimStale(nil, base, timeout) {
		t.Fatal("empty comments (orphan claim label) must be stale")
	}
	freshClaim := []github.ReviewRecord{
		{Body: github.FormatClaimMarker("implement", "W1", "status::implement", base.Add(-29*time.Minute)), CreatedAt: base.Add(-29 * time.Minute).Format(time.RFC3339)},
	}
	if github.IsClaimStale(freshClaim, base, timeout) {
		t.Fatal("29m old claim with 30m timeout must NOT be stale")
	}
	exactExpiry := []github.ReviewRecord{
		{Body: github.FormatClaimMarker("implement", "W1", "status::implement", base.Add(-30*time.Minute)), CreatedAt: base.Add(-30 * time.Minute).Format(time.RFC3339)},
	}
	if !github.IsClaimStale(exactExpiry, base, timeout) {
		t.Fatal("30m old claim with 30m timeout (>=) must be stale")
	}
	if _, ok := github.ArbitrateClaimWinner(exactExpiry, "implement", base, timeout); ok {
		t.Fatal("expired claim must be filtered out by ArbitrateClaimWinner")
	}

	// 5. Released claim leaves no active winner (orphan label is stale).
	released := []github.ReviewRecord{
		{Body: github.FormatClaimMarker("implement", "W1", "status::implement", base.Add(-5*time.Minute)), CreatedAt: base.Add(-5 * time.Minute).Format(time.RFC3339)},
		{Body: github.FormatReleaseMarker("implement", "W1", github.ReleaseReasonDone, base.Add(-2*time.Minute)), CreatedAt: base.Add(-2 * time.Minute).Format(time.RFC3339)},
	}
	if !github.IsClaimStale(released, base, timeout) {
		t.Fatal("all-released timeline with leftover claim label must be stale/orphan")
	}
	if _, ok := github.ArbitrateClaimWinner(released, "implement", base, timeout); ok {
		t.Fatal("released claim must not win arbitration")
	}

	// 6. Recovery anchor resets all prior claims globally.
	recovered := []github.ReviewRecord{
		{Body: github.FormatClaimMarker("implement", "W1", "status::implement", base.Add(-10*time.Minute)), CreatedAt: base.Add(-10 * time.Minute).Format(time.RFC3339)},
		{Body: github.FormatRecoveryMarker("status::implement", base.Add(-5*time.Minute)), CreatedAt: base.Add(-5 * time.Minute).Format(time.RFC3339)},
		{Body: github.FormatClaimMarker("implement", "W2", "status::implement", base.Add(-2*time.Minute)), CreatedAt: base.Add(-2 * time.Minute).Format(time.RFC3339)},
	}
	winner, ok = github.ArbitrateClaimWinner(recovered, "implement", base, timeout)
	if !ok || winner.WorkerID != "W2" {
		t.Fatalf("recovery anchor must reset prior claims so W2 wins, got (%+v, %v)", winner, ok)
	}
}

// threadSafeIssueSim simulates GitHub Issue labels + append-only comments under concurrent access.
type threadSafeIssueSim struct {
	mu           sync.Mutex
	labels       []string
	comments     []github.ReviewRecord
	onComment    func(body string, count int)
	onViewLabels func(viewCount int)
	viewCount    int
}

func (s *threadSafeIssueSim) executor() shared.CommandExecutor {
	return func(_ context.Context, _, stdin, name string, args ...string) (string, string, error) {
		if name != "gh" || len(args) < 2 {
			return "", "", errors.New("unexpected command: " + name + " " + strings.Join(args, " "))
		}
		switch args[0] + " " + args[1] {
		case "issue view":
			s.mu.Lock()
			s.viewCount++
			vc := s.viewCount
			lblObjs := make([]map[string]string, 0, len(s.labels))
			for _, l := range s.labels {
				lblObjs = append(lblObjs, map[string]string{"name": l})
			}
			commentsCopy := append([]github.ReviewRecord(nil), s.comments...)
			hook := s.onViewLabels
			s.mu.Unlock()
			if hook != nil {
				hook(vc)
			}
			raw, _ := json.Marshal(map[string]any{
				"number":   133,
				"state":    "OPEN",
				"labels":   lblObjs,
				"comments": commentsCopy,
			})
			return string(raw), "", nil
		case "issue comment":
			s.mu.Lock()
			s.comments = append(s.comments, github.ReviewRecord{
				Body:      stdin,
				CreatedAt: time.Now().UTC().Format(time.RFC3339),
			})
			cnt := len(s.comments)
			hook := s.onComment
			s.mu.Unlock()
			if hook != nil {
				hook(stdin, cnt)
			}
			return "", "", nil
		case "label create":
			return "", "", nil
		case "issue edit":
			s.mu.Lock()
			for i := 0; i < len(args); i++ {
				if args[i] == "--remove-label" && i+1 < len(args) {
					rem := args[i+1]
					filtered := s.labels[:0]
					for _, cur := range s.labels {
						if !strings.EqualFold(cur, rem) {
							filtered = append(filtered, cur)
						}
					}
					s.labels = filtered
				}
				if args[i] == "--add-label" && i+1 < len(args) {
					add := args[i+1]
					if !slices.ContainsFunc(s.labels, func(v string) bool { return strings.EqualFold(v, add) }) {
						s.labels = append(s.labels, add)
					}
				}
			}
			s.mu.Unlock()
			return "", "", nil
		}
		return "", "", errors.New("unexpected gh subcommand: " + strings.Join(args, " "))
	}
}

func (s *threadSafeIssueSim) snapshotLabels() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.labels...)
}

func TestDataLabels_ClaimIssue_ConcurrentRaceStaleReclaimAndZombieRelease(t *testing.T) {
	_, cfg := setupTestRepo(t)
	timeout := 30 * time.Minute

	// 1. Concurrent two-worker same-role claim race: both read unclaimed issue simultaneously,
	// both post claim comments before either arbitrates -> exactly 1 winner, 1 ErrClaimLost,
	// claim::implement stays intact, and winner can cleanly release afterward.
	t.Run("two_workers_same_role_concurrent_race", func(t *testing.T) {
		var (
			readBarrier    sync.WaitGroup
			commentBarrier sync.WaitGroup
		)
		readBarrier.Add(2)
		commentBarrier.Add(2)

		sim := &threadSafeIssueSim{
			labels: []string{github.LabelStatusImplement},
			onViewLabels: func(viewCount int) {
				if viewCount <= 2 {
					readBarrier.Done()
					readBarrier.Wait()
				}
			},
			onComment: func(body string, _ int) {
				if _, ok := github.ParseClaimMarker(body); ok {
					commentBarrier.Done()
					commentBarrier.Wait()
				}
			},
		}
		restore := shared.SetCommandExecutor(sim.executor())
		defer restore()

		type outcome struct {
			worker string
			err    error
		}
		results := make(chan outcome, 2)
		for _, worker := range []string{"worker-1", "worker-2"} {
			go func(w string) {
				err := github.ClaimIssue(context.Background(), cfg, 133, github.RoleImplement, w, github.LabelStatusImplement, timeout)
				results <- outcome{worker: w, err: err}
			}(worker)
		}

		var winners, losers []string
		for i := 0; i < 2; i++ {
			res := <-results
			switch {
			case res.err == nil:
				winners = append(winners, res.worker)
			case errors.Is(res.err, github.ErrClaimLost):
				losers = append(losers, res.worker)
			default:
				t.Fatalf("unexpected error for %s: %v", res.worker, res.err)
			}
		}
		if len(winners) != 1 || len(losers) != 1 {
			t.Fatalf("expected exactly 1 winner and 1 ErrClaimLost loser, got winners=%v losers=%v", winners, losers)
		}
		// Winner's claim::implement MUST remain intact (loser must not clobber it).
		gotLabels := sim.snapshotLabels()
		if !slices.Contains(gotLabels, github.LabelClaimImplement) || !slices.Contains(gotLabels, github.LabelStatusImplement) {
			t.Fatalf("winner's claim::implement must remain intact after race, got labels=%v", gotLabels)
		}

		// When the winner finishes and calls ReleaseClaim, claim::implement IS cleanly removed
		// while status::implement remains untouched.
		if err := github.ReleaseClaim(context.Background(), cfg, 133, github.RoleImplement, winners[0], github.ReleaseReasonDone); err != nil {
			t.Fatalf("winner ReleaseClaim failed: %v", err)
		}
		gotLabels = sim.snapshotLabels()
		if slices.Contains(gotLabels, github.LabelClaimImplement) {
			t.Fatalf("expected winner ReleaseClaim to remove claim::implement, got %v", gotLabels)
		}
		if !slices.Contains(gotLabels, github.LabelStatusImplement) {
			t.Fatalf("ReleaseClaim must not alter status::implement, got %v", gotLabels)
		}
	})

	// 2. Concurrent stale-reclaim race against expired W0:
	// W1 and W2 both observe expired W0 concurrently; W2 posts stale-reclaim(W0) + claim(W2)
	// AFTER W1 posts claim(W1). W1 MUST remain sole winner and W2 MUST get ErrClaimLost.
	t.Run("concurrent_stale_reclaim_prevents_split_brain", func(t *testing.T) {
		type workerCtxKey struct{}
		expiredTime := time.Now().UTC().Add(-2 * time.Hour)
		w1ClaimPosted := make(chan struct{})
		w2ClaimPosted := make(chan struct{})
		var (
			onceW1 sync.Once
			onceW2 sync.Once
		)

		sim := &threadSafeIssueSim{
			labels: []string{github.LabelStatusImplement, github.LabelClaimImplement},
			comments: []github.ReviewRecord{
				{
					Body:      github.FormatClaimMarker(github.RoleImplement, "W0", github.LabelStatusImplement, expiredTime),
					CreatedAt: expiredTime.Format(time.RFC3339),
				},
			},
		}

		var initialReads sync.WaitGroup
		initialReads.Add(2)
		sim.onViewLabels = func(viewCount int) {
			if viewCount <= 2 {
				initialReads.Done()
				initialReads.Wait()
			}
		}

		restore := shared.SetCommandExecutor(func(ctx context.Context, cwd, stdin, name string, args ...string) (string, string, error) {
			if name == "gh" && len(args) >= 2 && args[0] == "issue" && args[1] == "comment" {
				worker, _ := ctx.Value(workerCtxKey{}).(string)
				// Force W2's stale-reclaim(W0) and claim(W2) to land strictly AFTER W1's claim(W1).
				if worker == "W2" {
					<-w1ClaimPosted
				}
				out, errOut, err := sim.executor()(ctx, cwd, stdin, name, args...)
				if cm, ok := github.ParseClaimMarker(stdin); ok && cm.WorkerID == "W1" {
					onceW1.Do(func() { close(w1ClaimPosted) })
					// Hold W1 until W2 has also posted stale-reclaim(W0) + claim(W2) so both
					// workers arbitrate over the complete interleaved timeline.
					<-w2ClaimPosted
				}
				if cm, ok := github.ParseClaimMarker(stdin); ok && cm.WorkerID == "W2" {
					onceW2.Do(func() { close(w2ClaimPosted) })
				}
				return out, errOut, err
			}
			return sim.executor()(ctx, cwd, stdin, name, args...)
		})
		defer restore()

		var (
			errW1, errW2 error
			wg           sync.WaitGroup
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			ctx := context.WithValue(context.Background(), workerCtxKey{}, "W1")
			errW1 = github.ClaimIssue(ctx, cfg, 133, github.RoleImplement, "W1", github.LabelStatusImplement, timeout)
		}()
		go func() {
			defer wg.Done()
			ctx := context.WithValue(context.Background(), workerCtxKey{}, "W2")
			errW2 = github.ClaimIssue(ctx, cfg, 133, github.RoleImplement, "W2", github.LabelStatusImplement, timeout)
		}()
		wg.Wait()

		if errW1 != nil {
			t.Fatalf("expected W1 to win stale-reclaim race, got error: %v", errW1)
		}
		if !errors.Is(errW2, github.ErrClaimLost) {
			t.Fatalf("expected W2 to lose with ErrClaimLost, got: %v", errW2)
		}
		gotLabels := sim.snapshotLabels()
		if !slices.Contains(gotLabels, github.LabelClaimImplement) {
			t.Fatalf("expected W1's claim::implement to stay intact, got %v", gotLabels)
		}
		// Verify exact interleaved comment order: claim(W0), stale-reclaim(W0), claim(W1), stale-reclaim(W0), claim(W2), release(W2, claim-lost).
		sim.mu.Lock()
		commentsCopy := append([]github.ReviewRecord(nil), sim.comments...)
		sim.mu.Unlock()
		if len(commentsCopy) < 5 {
			t.Fatalf("expected at least 5 timeline comments, got %d: %+v", len(commentsCopy), commentsCopy)
		}
		if rm, ok := github.ParseReleaseMarker(commentsCopy[3].Body); !ok || rm.WorkerID != "W0" || rm.Reason != github.ReleaseReasonStaleReclaim {
			t.Fatalf("expected W2's stale-reclaim(W0) after W1's claim at index 3, got %q", commentsCopy[3].Body)
		}
	})

	// 3. Active non-stale claim fails immediately with ErrAlreadyClaimed (zero writes).
	t.Run("active_non_stale_claim_returns_ErrAlreadyClaimed", func(t *testing.T) {
		recent := time.Now().UTC().Add(-5 * time.Minute)
		sim := &threadSafeIssueSim{
			labels: []string{github.LabelStatusImplement, github.LabelClaimImplement},
			comments: []github.ReviewRecord{
				{
					Body:      github.FormatClaimMarker(github.RoleImplement, "W-active", github.LabelStatusImplement, recent),
					CreatedAt: recent.Format(time.RFC3339),
				},
			},
		}
		restore := shared.SetCommandExecutor(sim.executor())
		defer restore()

		err := github.ClaimIssue(context.Background(), cfg, 133, github.RoleImplement, "W-new", github.LabelStatusImplement, timeout)
		if !errors.Is(err, github.ErrAlreadyClaimed) {
			t.Fatalf("expected ErrAlreadyClaimed, got: %v", err)
		}
		if len(sim.comments) != 1 {
			t.Fatalf("ErrAlreadyClaimed must not post any comments, got %d", len(sim.comments))
		}
	})

	// 4. Orphan claim::implement label (no claim comments) is detected as stale and recovered.
	t.Run("orphan_claim_label_recovered", func(t *testing.T) {
		sim := &threadSafeIssueSim{
			labels: []string{github.LabelStatusImplement, github.LabelClaimImplement},
		}
		restore := shared.SetCommandExecutor(sim.executor())
		defer restore()

		if err := github.ClaimIssue(context.Background(), cfg, 133, github.RoleImplement, "W-recover", github.LabelStatusImplement, timeout); err != nil {
			t.Fatalf("orphan claim recovery failed: %v", err)
		}
		if len(sim.comments) != 2 {
			t.Fatalf("expected stale-reclaim + claim comments, got %d: %+v", len(sim.comments), sim.comments)
		}
		if rm, ok := github.ParseReleaseMarker(sim.comments[0].Body); !ok || rm.Reason != github.ReleaseReasonStaleReclaim {
			t.Fatalf("expected stale-reclaim marker first, got %q", sim.comments[0].Body)
		}
		if !slices.Contains(sim.snapshotLabels(), github.LabelClaimImplement) {
			t.Fatalf("expected claim::implement present after orphan recovery, got %v", sim.snapshotLabels())
		}
	})

	// 5. Late zombie worker calling ReleaseClaim after a newer worker reclaimed MUST NOT strip claim::implement.
	t.Run("late_zombie_release_does_not_strip_new_winner_label", func(t *testing.T) {
		expired := time.Now().UTC().Add(-2 * time.Hour)
		sim := &threadSafeIssueSim{
			labels: []string{github.LabelStatusImplement, github.LabelClaimImplement},
			comments: []github.ReviewRecord{
				{
					Body:      github.FormatClaimMarker(github.RoleImplement, "W-zombie", github.LabelStatusImplement, expired),
					CreatedAt: expired.Format(time.RFC3339),
				},
			},
		}
		restore := shared.SetCommandExecutor(sim.executor())
		defer restore()

		// W-fresh reclaims expired W-zombie.
		if err := github.ClaimIssue(context.Background(), cfg, 133, github.RoleImplement, "W-fresh", github.LabelStatusImplement, timeout); err != nil {
			t.Fatalf("W-fresh reclaim failed: %v", err)
		}

		// Late W-zombie wakes up and calls ReleaseClaim -> must post release(W-zombie)
		// but MUST NOT remove claim::implement because W-fresh is the active winner!
		if err := github.ReleaseClaim(context.Background(), cfg, 133, github.RoleImplement, "W-zombie", github.ReleaseReasonError); err != nil {
			t.Fatalf("late zombie ReleaseClaim failed: %v", err)
		}
		if !slices.Contains(sim.snapshotLabels(), github.LabelClaimImplement) {
			t.Fatalf("late zombie ReleaseClaim stripped W-fresh's claim::implement! labels=%v", sim.snapshotLabels())
		}

		// When W-fresh later releases its own claim, claim::implement IS cleanly removed.
		if err := github.ReleaseClaim(context.Background(), cfg, 133, github.RoleImplement, "W-fresh", github.ReleaseReasonDone); err != nil {
			t.Fatalf("W-fresh ReleaseClaim failed: %v", err)
		}
		if slices.Contains(sim.snapshotLabels(), github.LabelClaimImplement) {
			t.Fatalf("expected W-fresh ReleaseClaim to remove claim::implement, got %v", sim.snapshotLabels())
		}
		if !slices.Contains(sim.snapshotLabels(), github.LabelStatusImplement) {
			t.Fatalf("expected status::implement preserved, got %v", sim.snapshotLabels())
		}
	})

	// 6. Expected status mismatch fails fast with zero writes.
	t.Run("status_mismatch_fails_fast", func(t *testing.T) {
		sim := &threadSafeIssueSim{
			labels: []string{github.LabelStatusDesign},
		}
		restore := shared.SetCommandExecutor(sim.executor())
		defer restore()

		if err := github.ClaimIssue(context.Background(), cfg, 133, github.RoleImplement, "W1", github.LabelStatusImplement, timeout); err == nil {
			t.Fatal("expected status mismatch to fail")
		}
		if len(sim.comments) != 0 {
			t.Fatalf("expected zero comments on status mismatch, got %d", len(sim.comments))
		}
	})
}

func TestDataLabels_HTTP2_TransitionClaimAndRelease(t *testing.T) {
	_, cfg := setupTestRepo(t)

	var (
		mu         sync.Mutex
		repoLabels = map[string]string{
			"status::design":    "LA_design",
			"status::implement": "LA_impl",
			"status::human":     "LA_human",
			"claim::implement":  "LA_claim_impl",
		}
		issueLabels   = []string{"status::design"}
		issueComments []map[string]any
	)

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments") {
			var body struct {
				Body string `json:"body"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			issueComments = append(issueComments, map[string]any{
				"body":      body.Body,
				"createdAt": time.Now().UTC().Format(time.RFC3339),
			})
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":1}`))
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/graphql" {
			var req struct {
				Query     string         `json:"query"`
				Variables map[string]any `json:"variables"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			defer mu.Unlock()

			if strings.Contains(req.Query, "addLabelsToLabelable") || strings.Contains(req.Query, "removeLabelsFromLabelable") {
				idToName := make(map[string]string, len(repoLabels))
				for name, id := range repoLabels {
					idToName[id] = name
				}
				toSlice := func(v any) []string {
					arr, _ := v.([]any)
					out := make([]string, 0, len(arr))
					for _, x := range arr {
						if s, ok := x.(string); ok {
							out = append(out, s)
						}
					}
					return out
				}
				remSet := map[string]bool{}
				for _, id := range toSlice(req.Variables["removeIds"]) {
					remSet[idToName[id]] = true
				}
				filtered := issueLabels[:0]
				for _, cur := range issueLabels {
					if !remSet[strings.ToLower(cur)] {
						filtered = append(filtered, cur)
					}
				}
				for _, id := range toSlice(req.Variables["addIds"]) {
					name := idToName[id]
					if name != "" && !slices.Contains(filtered, name) {
						filtered = append(filtered, name)
					}
				}
				issueLabels = filtered
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{
						"addLabelsToLabelable":      map[string]any{"clientMutationId": nil},
						"removeLabelsFromLabelable": map[string]any{"clientMutationId": nil},
					},
				})
				return
			}

			lblNodes := make([]map[string]any, 0, len(issueLabels))
			for _, name := range issueLabels {
				lblNodes = append(lblNodes, map[string]any{
					"id":   repoLabels[strings.ToLower(name)],
					"name": name,
				})
			}
			repoMap := map[string]any{
				"issue": map[string]any{
					"id":       "I_133",
					"number":   133,
					"title":    "HTTP2 Data test",
					"state":    "OPEN",
					"labels":   map[string]any{"nodes": lblNodes},
					"comments": map[string]any{"nodes": append([]map[string]any(nil), issueComments...)},
				},
			}
			for i := 0; i < 4; i++ {
				key := "lbl" + strconv.Itoa(i)
				if name, ok := req.Variables[key].(string); ok {
					if id, exists := repoLabels[strings.ToLower(name)]; exists {
						repoMap[key] = map[string]any{"id": id, "name": name}
					} else {
						repoMap[key] = nil
					}
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{"repository": repoMap},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()

	restoreHTTP := github.SetHTTPClientForTest(srv.Client(), srv.URL)
	defer restoreHTTP()
	t.Setenv("GH_TOKEN", "test-token")
	t.Setenv("GH_REPO", "AwayerCode/Andon")

	// Transition design -> implement over HTTP/2 GraphQL.
	if _, err := github.TransitionStatus(context.Background(), cfg, 133, github.LabelStatusImplement, true); err != nil {
		t.Fatalf("HTTP2 TransitionStatus failed: %v", err)
	}
	// Claim as W1 over HTTP/2 GraphQL + REST comments.
	if err := github.ClaimIssue(context.Background(), cfg, 133, github.RoleImplement, "W1", github.LabelStatusImplement, 30*time.Minute); err != nil {
		t.Fatalf("HTTP2 ClaimIssue failed: %v", err)
	}
	// Release as W1 over HTTP/2.
	if err := github.ReleaseClaim(context.Background(), cfg, 133, github.RoleImplement, "W1", github.ReleaseReasonDone); err != nil {
		t.Fatalf("HTTP2 ReleaseClaim failed: %v", err)
	}
	// Escalate and recover over HTTP/2.
	if err := github.EscalateToHuman(context.Background(), cfg, 133, "blocked on spec"); err != nil {
		t.Fatalf("HTTP2 EscalateToHuman failed: %v", err)
	}
	if err := github.RecoverFromHuman(context.Background(), cfg, 133, github.LabelStatusImplement); err != nil {
		t.Fatalf("HTTP2 RecoverFromHuman failed: %v", err)
	}

	mu.Lock()
	finalLabels := append([]string(nil), issueLabels...)
	commentCount := len(issueComments)
	mu.Unlock()
	if !slices.Contains(finalLabels, github.LabelStatusImplement) || slices.Contains(finalLabels, github.LabelStatusHuman) || slices.Contains(finalLabels, github.LabelClaimImplement) {
		t.Fatalf("unexpected final labels after HTTP/2 lifecycle: %v", finalLabels)
	}
	if commentCount != 4 {
		t.Fatalf("expected 4 lifecycle comments (claim, release, escalate, recovery), got %d", commentCount)
	}
	_ = fmt.Sprint(finalLabels)
}

func TestTaskStatusLabels_ConstantsSpecsParsingAndJSON(t *testing.T) {
	wantTasks := []string{"task::design", "task::implement", "task::verify"}
	wantStatuses := []string{"status::todo", "status::in-progress", "status::block", "status::done"}

	if !reflect.DeepEqual(github.TaskLabels, wantTasks) {
		t.Fatalf("TaskLabels = %v, want %v", github.TaskLabels, wantTasks)
	}
	if !reflect.DeepEqual(github.TaskStatusLabels, wantStatuses) {
		t.Fatalf("TaskStatusLabels = %v, want %v", github.TaskStatusLabels, wantStatuses)
	}

	for _, l := range append(slices.Clone(wantTasks), wantStatuses...) {
		spec, ok := github.TaskStatusLabelSpec(l)
		if !ok || spec.Name != l || spec.Color == "" || spec.Description == "" {
			t.Fatalf("expected valid TaskStatusLabelSpec for %q, got (%+v, %v)", l, spec, ok)
		}
	}
	for _, invalid := range []string{"task::unknown", "status::human", "status::design", "claim::implement"} {
		if _, ok := github.TaskStatusLabelSpec(invalid); ok {
			t.Fatalf("TaskStatusLabelSpec(%q) must return false", invalid)
		}
	}

	// Role <-> Task mapping
	for _, tc := range []struct {
		role string
		task string
	}{
		{github.RoleDesign, github.LabelTaskDesign},
		{github.RoleImplement, github.LabelTaskImplement},
		{github.RoleVerify, github.LabelTaskVerify},
	} {
		if got, ok := github.TaskForRole(tc.role); !ok || got != tc.task {
			t.Fatalf("TaskForRole(%q) = (%q, %v), want (%q, true)", tc.role, got, ok, tc.task)
		}
		if got, ok := github.RoleForTask(tc.task); !ok || got != tc.role {
			t.Fatalf("RoleForTask(%q) = (%q, %v), want (%q, true)", tc.task, got, ok, tc.role)
		}
	}
	if _, ok := github.TaskForRole("unknown"); ok {
		t.Fatal("TaskForRole(unknown) must return false")
	}
	if _, ok := github.RoleForTask("task::unknown"); ok {
		t.Fatal("RoleForTask(task::unknown) must return false")
	}

	// Unmanaged issues (neither task::* nor status::*)
	unmanaged := github.ParseTaskStatusLabels([]string{"bug", "area:cli"})
	if unmanaged.Managed || unmanaged.Valid || unmanaged.Error != "" || len(unmanaged.Errors) != 0 {
		t.Fatalf("expected unmanaged state, got %+v", unmanaged)
	}
	if empty := github.ParseTaskStatusLabels(nil); empty.Managed || empty.Valid {
		t.Fatalf("expected nil labels to be unmanaged, got %+v", empty)
	}

	// All 12 valid orthogonal combinations with case normalization and JSON tags
	for _, task := range wantTasks {
		for _, st := range wantStatuses {
			parsed := github.ParseTaskStatusLabels([]string{strings.ToUpper(task), strings.ToUpper(st), "area:github"})
			if !parsed.Managed || !parsed.Valid || parsed.Task != task || parsed.Status != st || parsed.Error != "" {
				t.Fatalf("ParseTaskStatusLabels(%q, %q) = %+v", task, st, parsed)
			}
			wantRole, _ := github.RoleForTask(task)
			if parsed.Role != wantRole {
				t.Fatalf("parsed.Role = %q, want %q", parsed.Role, wantRole)
			}
		}
	}

	// Verify IssueSummary.TaskStatusLabels() and clean JSON serialization
	var summary github.IssueSummary
	if err := json.Unmarshal([]byte(`{"number":148,"labels":[{"name":"task::implement"},{"name":"status::in-progress"}]}`), &summary); err != nil {
		t.Fatal(err)
	}
	state := summary.TaskStatusLabels()
	if !state.Managed || !state.Valid || state.Task != github.LabelTaskImplement || state.Status != github.LabelStatusInProgress || state.Role != github.RoleImplement {
		t.Fatalf("IssueSummary.TaskStatusLabels() = %+v", state)
	}
	rawJSON, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("json.Marshal(TaskStatusState) failed: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(rawJSON, &decoded); err != nil {
		t.Fatalf("json.Unmarshal failed: %v", err)
	}
	if decoded["managed"] != true || decoded["valid"] != true || decoded["task"] != github.LabelTaskImplement || decoded["status"] != github.LabelStatusInProgress || decoded["role"] != github.RoleImplement {
		t.Fatalf("unexpected JSON representation of TaskStatusState: %s", string(rawJSON))
	}

	// Malformed / partial / duplicate / invalid label cases
	invalidCases := []struct {
		name        string
		labels      []string
		wantErrPart string
	}{
		{"only_task", []string{"task::implement"}, "missing status::*"},
		{"only_status", []string{"status::todo"}, "missing task::*"},
		{"duplicate_tasks", []string{"task::design", "task::implement", "status::todo"}, "conflicting task::*"},
		{"duplicate_statuses", []string{"task::implement", "status::todo", "status::block"}, "conflicting status::*"},
		{"invalid_task", []string{"task::bogus", "status::todo"}, "invalid task/status label"},
		{"invalid_status", []string{"task::implement", "status::bogus"}, "invalid task/status label"},
		{"legacy_status_human", []string{"task::implement", "status::human"}, "invalid task/status label"},
		{"legacy_status_design", []string{"status::design"}, "invalid task/status label"},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			parsed := github.ParseTaskStatusLabels(tc.labels)
			if !parsed.Managed || parsed.Valid {
				t.Fatalf("expected managed+invalid TaskStatusState for %v, got %+v", tc.labels, parsed)
			}
			if !strings.Contains(parsed.Error, tc.wantErrPart) {
				t.Fatalf("parsed.Error(%v) = %q, want substring %q", tc.labels, parsed.Error, tc.wantErrPart)
			}
		})
	}
}

func TestTaskStatusLabels_ValidateTransitionMatrix(t *testing.T) {
	type state struct {
		task   string
		status string
	}

	legal := map[[2]state]bool{
		// Unmanaged initial enrollment
		{{"", ""}, {github.LabelTaskDesign, github.LabelStatusTodo}}:      true,
		{{"", ""}, {github.LabelTaskImplement, github.LabelStatusTodo}}:   true,
		{{"", ""}, {github.LabelTaskDesign, github.LabelStatusBlock}}:     true,
		{{"", ""}, {github.LabelTaskImplement, github.LabelStatusBlock}}:  true,
		{{"", ""}, {github.LabelTaskVerify, github.LabelStatusBlock}}:     true,

		// Cross-task handoffs
		{{github.LabelTaskDesign, github.LabelStatusInProgress}, {github.LabelTaskImplement, github.LabelStatusTodo}}: true,
		{{github.LabelTaskDesign, github.LabelStatusDone}, {github.LabelTaskImplement, github.LabelStatusTodo}}:       true,
		{{github.LabelTaskImplement, github.LabelStatusInProgress}, {github.LabelTaskVerify, github.LabelStatusTodo}}: true,
		{{github.LabelTaskImplement, github.LabelStatusDone}, {github.LabelTaskVerify, github.LabelStatusTodo}}:       true,
		{{github.LabelTaskVerify, github.LabelStatusInProgress}, {github.LabelTaskImplement, github.LabelStatusTodo}}: true,
	}

	// Same-task legal transitions for every canonical task
	for _, task := range github.TaskLabels {
		for _, st := range github.TaskStatusLabels {
			legal[[2]state{{task, st}, {task, st}}] = true // idempotent
		}
		legal[[2]state{{task, github.LabelStatusTodo}, {task, github.LabelStatusInProgress}}] = true
		legal[[2]state{{task, github.LabelStatusTodo}, {task, github.LabelStatusBlock}}] = true
		legal[[2]state{{task, github.LabelStatusInProgress}, {task, github.LabelStatusTodo}}] = true
		legal[[2]state{{task, github.LabelStatusInProgress}, {task, github.LabelStatusBlock}}] = true
		legal[[2]state{{task, github.LabelStatusInProgress}, {task, github.LabelStatusDone}}] = true
		legal[[2]state{{task, github.LabelStatusBlock}, {task, github.LabelStatusTodo}}] = true
	}

	var allTargets []state
	for _, task := range github.TaskLabels {
		for _, st := range github.TaskStatusLabels {
			allTargets = append(allTargets, state{task, st})
		}
	}
	allSources := append([]state{{"", ""}}, allTargets...)

	for _, from := range allSources {
		for _, to := range allTargets {
			err := github.ValidateTaskStatusTransition(from.task, from.status, to.task, to.status)
			wantOK := legal[[2]state{from, to}]
			if wantOK && err != nil {
				t.Fatalf("expected legal transition (%q, %q) -> (%q, %q), got error: %v", from.task, from.status, to.task, to.status, err)
			}
			if !wantOK && err == nil {
				t.Fatalf("expected illegal transition (%q, %q) -> (%q, %q) to fail", from.task, from.status, to.task, to.status)
			}
		}
	}

	// Incomplete or invalid arguments must fail
	badInputs := [][4]string{
		{github.LabelTaskDesign, "", github.LabelTaskDesign, github.LabelStatusTodo},
		{"", github.LabelStatusTodo, github.LabelTaskDesign, github.LabelStatusTodo},
		{"task::bogus", github.LabelStatusTodo, github.LabelTaskDesign, github.LabelStatusTodo},
		{github.LabelTaskDesign, "status::bogus", github.LabelTaskDesign, github.LabelStatusTodo},
		{github.LabelTaskDesign, github.LabelStatusTodo, "task::bogus", github.LabelStatusInProgress},
		{github.LabelTaskDesign, github.LabelStatusTodo, github.LabelTaskDesign, "status::human"},
	}
	for _, tc := range badInputs {
		if err := github.ValidateTaskStatusTransition(tc[0], tc[1], tc[2], tc[3]); err == nil {
			t.Fatalf("expected ValidateTaskStatusTransition(%q, %q, %q, %q) to fail", tc[0], tc[1], tc[2], tc[3])
		}
	}
}

func TestTaskStatusLabels_UnblockMarkerRoundTripAndFencedImmunity(t *testing.T) {
	ts := time.Date(2026, 12, 8, 15, 30, 0, 0, time.UTC)
	raw := github.FormatUnblockMarker(github.LabelTaskImplement, ts)
	want := "<!-- andon:unblock task=task::implement ts=2026-12-08T15:30:00Z -->"
	if raw != want {
		t.Fatalf("FormatUnblockMarker = %q, want %q", raw, want)
	}

	parsed, ok := github.ParseUnblockMarker(raw + "\n\nUnblocked.")
	if !ok || parsed.Task != github.LabelTaskImplement || !parsed.Timestamp.Equal(ts) {
		t.Fatalf("ParseUnblockMarker failed: (%+v, %v)", parsed, ok)
	}

	// Fenced and blockquoted markers must be ignored
	fenced := "```html\n" + raw + "\n```\n~~~\n" + raw + "\n~~~\n> " + raw
	if _, ok := github.ParseUnblockMarker(fenced); ok {
		t.Fatal("fenced and blockquoted unblock markers must be ignored")
	}

	// Malformed task or timestamp must be ignored
	if _, ok := github.ParseUnblockMarker("<!-- andon:unblock task=task::bogus ts=2026-12-08T15:30:00Z -->"); ok {
		t.Fatal("invalid task in unblock marker must be rejected")
	}
	if _, ok := github.ParseUnblockMarker("<!-- andon:unblock task=task::implement ts=not-a-time -->"); ok {
		t.Fatal("invalid ts in unblock marker must be rejected")
	}
}

func TestTaskStatusLabels_TransitionBlockUnblockAndPromoteCLI(t *testing.T) {
	_, cfg := setupTestRepo(t)

	var (
		mu            sync.Mutex
		labels        = []string{"area:github"}
		comments      []string
		createdLabels []string
		missingOnce   bool
	)

	restore := shared.SetCommandExecutor(func(_ context.Context, _, stdin, name string, args ...string) (string, string, error) {
		cmdStr := name + " " + strings.Join(args, " ")
		mu.Lock()
		defer mu.Unlock()

		if name == "gh" && len(args) >= 2 {
			switch args[0] + " " + args[1] {
			case "issue view":
				lblObjs := make([]map[string]string, 0, len(labels))
				for _, l := range labels {
					lblObjs = append(lblObjs, map[string]string{"name": l})
				}
				raw, _ := json.Marshal(map[string]any{"number": 148, "labels": lblObjs})
				return string(raw), "", nil
			case "issue comment":
				comments = append(comments, stdin)
				return "", "", nil
			case "label create":
				if len(args) >= 3 {
					createdLabels = append(createdLabels, args[2])
				}
				return "", "", nil
			case "issue edit":
				if missingOnce {
					missingOnce = false
					return "", "could not add label: 'task::design' not found", errors.New("422 label not found")
				}
				for i := 0; i < len(args); i++ {
					if args[i] == "--remove-label" && i+1 < len(args) {
						rem := args[i+1]
						filtered := labels[:0]
						for _, cur := range labels {
							if !strings.EqualFold(cur, rem) {
								filtered = append(filtered, cur)
							}
						}
						labels = filtered
					}
					if args[i] == "--add-label" && i+1 < len(args) {
						add := args[i+1]
						if !slices.ContainsFunc(labels, func(s string) bool { return strings.EqualFold(s, add) }) {
							labels = append(labels, add)
						}
					}
				}
				return "", "", nil
			}
		}
		return "", "", errors.New("unexpected command: " + cmdStr)
	})
	defer restore()

	// 1. Initial enrollment to (task::design, status::todo) auto-creates missing labels and posts ZERO comments.
	missingOnce = true
	plan, err := github.TransitionTask(context.Background(), cfg, 148, github.LabelTaskDesign, github.LabelStatusTodo)
	if err != nil {
		t.Fatalf("TransitionTask initial design/todo failed: %v", err)
	}
	if plan.Task != github.LabelTaskDesign || plan.Status != github.LabelStatusTodo {
		t.Fatalf("unexpected plan: %+v", plan)
	}
	if !slices.Contains(createdLabels, github.LabelTaskDesign) || !slices.Contains(createdLabels, github.LabelStatusTodo) {
		t.Fatalf("expected missing task::design and status::todo to be auto-created, got %v", createdLabels)
	}
	if len(comments) != 0 {
		t.Fatalf("TransitionTask must not post machine comments, got %d", len(comments))
	}
	if !slices.Contains(labels, "area:github") {
		t.Fatalf("unrelated label area:github must be preserved, got %v", labels)
	}

	// 2. Claim (todo -> in-progress) and complete design (in-progress -> done) with zero comments.
	if _, err := github.TransitionTask(context.Background(), cfg, 148, github.LabelTaskDesign, github.LabelStatusInProgress); err != nil {
		t.Fatalf("design todo->in-progress failed: %v", err)
	}
	// PromoteDesignTask rejects design + in-progress (must be design + done).
	if _, err := github.PromoteDesignTask(context.Background(), cfg, 148); err == nil {
		t.Fatal("expected PromoteDesignTask to reject task::design + status::in-progress")
	}
	if _, err := github.TransitionTask(context.Background(), cfg, 148, github.LabelTaskDesign, github.LabelStatusDone); err != nil {
		t.Fatalf("design in-progress->done failed: %v", err)
	}
	// BlockIssue on status::done must fail BEFORE posting any comment.
	if err := github.BlockIssue(context.Background(), cfg, 148, github.LabelTaskDesign, "cannot block done"); err == nil {
		t.Fatal("expected BlockIssue on status::done to fail")
	}
	if len(comments) != 0 {
		t.Fatalf("failed BlockIssue must not post comment, got %d", len(comments))
	}

	// 3. PromoteDesignTask transitions (task::design, status::done) -> (task::implement, status::todo) with zero comments.
	labels = append(labels, github.LabelClaimDesign) // stray legacy claim::* should be cleaned up
	promotePlan, err := github.PromoteDesignTask(context.Background(), cfg, 148)
	if err != nil {
		t.Fatalf("PromoteDesignTask failed: %v", err)
	}
	if promotePlan.Task != github.LabelTaskImplement || promotePlan.Status != github.LabelStatusTodo {
		t.Fatalf("unexpected promotePlan: %+v", promotePlan)
	}
	if !slices.Contains(labels, github.LabelTaskImplement) || !slices.Contains(labels, github.LabelStatusTodo) ||
		slices.Contains(labels, github.LabelTaskDesign) || slices.Contains(labels, github.LabelStatusDone) ||
		slices.Contains(labels, github.LabelClaimDesign) {
		t.Fatalf("unexpected labels after PromoteDesignTask: %v", labels)
	}
	if len(comments) != 0 {
		t.Fatalf("PromoteDesignTask must not post comments, got %d", len(comments))
	}

	// 4. BlockIssue rejects cross-task mismatch BEFORE posting comment.
	if err := github.BlockIssue(context.Background(), cfg, 148, github.LabelTaskDesign, "wrong task"); err == nil {
		t.Fatal("expected BlockIssue with mismatched task to fail")
	}
	if len(comments) != 0 {
		t.Fatalf("mismatched BlockIssue must not post comment, got %d", len(comments))
	}

	// 5. BlockIssue preserving task::implement (also test empty currentTask auto-preserves).
	if err := github.BlockIssue(context.Background(), cfg, 148, "", "missing API spec"); err != nil {
		t.Fatalf("BlockIssue failed: %v", err)
	}
	if !slices.Contains(labels, github.LabelTaskImplement) || !slices.Contains(labels, github.LabelStatusBlock) || slices.Contains(labels, github.LabelStatusTodo) {
		t.Fatalf("unexpected labels after BlockIssue: %v", labels)
	}
	if len(comments) != 1 || !strings.Contains(comments[0], "<!-- andon:block task=task::implement ") || !strings.Contains(comments[0], "missing API spec") {
		t.Fatalf("expected structured block comment, got: %v", comments)
	}

	// 6. UnblockIssue posts andon:unblock anchor and restores status::block -> status::todo preserving task::implement.
	if err := github.UnblockIssue(context.Background(), cfg, 148); err != nil {
		t.Fatalf("UnblockIssue failed: %v", err)
	}
	if !slices.Contains(labels, github.LabelTaskImplement) || !slices.Contains(labels, github.LabelStatusTodo) || slices.Contains(labels, github.LabelStatusBlock) {
		t.Fatalf("unexpected labels after UnblockIssue: %v", labels)
	}
	if len(comments) != 2 {
		t.Fatalf("expected 2 comments (block + unblock), got %d", len(comments))
	}
	um, ok := github.ParseUnblockMarker(comments[1])
	if !ok || um.Task != github.LabelTaskImplement {
		t.Fatalf("expected parseable andon:unblock marker for task::implement, got (%+v, %v) from %q", um, ok, comments[1])
	}

	// 7. UnblockIssue fails on non-block status without posting comment.
	if err := github.UnblockIssue(context.Background(), cfg, 148); err == nil {
		t.Fatal("expected UnblockIssue on status::todo to fail")
	}
	if len(comments) != 2 {
		t.Fatalf("failed UnblockIssue must not post comment, got %d", len(comments))
	}

	// 8. Malformed/partial labels can be repaired via BlockIssue with explicit currentTask.
	labels = []string{github.LabelStatusTodo, "area:github"}
	if err := github.BlockIssue(context.Background(), cfg, 148, github.LabelTaskVerify, "missing task label"); err != nil {
		t.Fatalf("BlockIssue on partial labels failed: %v", err)
	}
	if !slices.Contains(labels, github.LabelTaskVerify) || !slices.Contains(labels, github.LabelStatusBlock) || slices.Contains(labels, github.LabelStatusTodo) {
		t.Fatalf("unexpected labels after repairing partial labels via BlockIssue: %v", labels)
	}
}

func TestTaskStatusLabels_HTTP2_LifecycleAndMissingLabelAutoCreate(t *testing.T) {
	_, cfg := setupTestRepo(t)

	var (
		mu         sync.Mutex
		repoLabels = map[string]string{
			"task::design":  "LA_task_design",
			"status::done":  "LA_status_done",
			"status::block": "LA_status_block",
		}
		issueLabels   = []string{github.LabelTaskDesign, github.LabelStatusDone, "area:github"}
		issueComments []map[string]any
		createdREST   []string
	)

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/labels") {
			var body struct {
				Name string `json:"name"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			id := "LA_created_" + body.Name
			repoLabels[strings.ToLower(body.Name)] = id
			createdREST = append(createdREST, body.Name)
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"node_id": id, "name": body.Name})
			return
		}
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments") {
			var body struct {
				Body string `json:"body"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			issueComments = append(issueComments, map[string]any{
				"body":      body.Body,
				"createdAt": time.Now().UTC().Format(time.RFC3339),
			})
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":1}`))
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/graphql" {
			var req struct {
				Query     string         `json:"query"`
				Variables map[string]any `json:"variables"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			defer mu.Unlock()

			if strings.Contains(req.Query, "addLabelsToLabelable") || strings.Contains(req.Query, "removeLabelsFromLabelable") {
				idToName := make(map[string]string, len(repoLabels))
				for name, id := range repoLabels {
					idToName[id] = name
				}
				toSlice := func(v any) []string {
					arr, _ := v.([]any)
					out := make([]string, 0, len(arr))
					for _, x := range arr {
						if s, ok := x.(string); ok {
							out = append(out, s)
						}
					}
					return out
				}
				remSet := map[string]bool{}
				for _, id := range toSlice(req.Variables["removeIds"]) {
					remSet[idToName[id]] = true
				}
				filtered := issueLabels[:0]
				for _, cur := range issueLabels {
					if !remSet[strings.ToLower(cur)] {
						filtered = append(filtered, cur)
					}
				}
				for _, id := range toSlice(req.Variables["addIds"]) {
					name := idToName[id]
					if name != "" && !slices.Contains(filtered, name) {
						filtered = append(filtered, name)
					}
				}
				issueLabels = filtered
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{
						"addLabelsToLabelable":      map[string]any{"clientMutationId": nil},
						"removeLabelsFromLabelable": map[string]any{"clientMutationId": nil},
					},
				})
				return
			}

			lblNodes := make([]map[string]any, 0, len(issueLabels))
			for _, name := range issueLabels {
				lblNodes = append(lblNodes, map[string]any{
					"id":   repoLabels[strings.ToLower(name)],
					"name": name,
				})
			}
			repoMap := map[string]any{
				"issue": map[string]any{
					"id":     "I_148",
					"number": 148,
					"labels": map[string]any{"nodes": lblNodes},
				},
			}
			for i := 0; i < 4; i++ {
				key := "lbl" + strconv.Itoa(i)
				if name, ok := req.Variables[key].(string); ok {
					if id, exists := repoLabels[strings.ToLower(name)]; exists {
						repoMap[key] = map[string]any{"id": id, "name": name}
					} else {
						repoMap[key] = nil
					}
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{"repository": repoMap},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()

	restoreHTTP := github.SetHTTPClientForTest(srv.Client(), srv.URL)
	defer restoreHTTP()
	t.Setenv("GH_TOKEN", "test-token")
	t.Setenv("GH_REPO", "AwayerCode/Andon")

	// 1. PromoteDesignTask over HTTP/2 auto-creates missing task::implement and status::todo via REST, posts zero comments.
	if _, err := github.PromoteDesignTask(context.Background(), cfg, 148); err != nil {
		t.Fatalf("HTTP2 PromoteDesignTask failed: %v", err)
	}
	// 2. TransitionTask to in-progress (auto-creates status::in-progress), posts zero comments.
	if _, err := github.TransitionTask(context.Background(), cfg, 148, github.LabelTaskImplement, github.LabelStatusInProgress); err != nil {
		t.Fatalf("HTTP2 TransitionTask implement/in-progress failed: %v", err)
	}
	// 3. BlockIssue and UnblockIssue over HTTP/2.
	if err := github.BlockIssue(context.Background(), cfg, 148, github.LabelTaskImplement, "rework limit reached"); err != nil {
		t.Fatalf("HTTP2 BlockIssue failed: %v", err)
	}
	if err := github.UnblockIssue(context.Background(), cfg, 148); err != nil {
		t.Fatalf("HTTP2 UnblockIssue failed: %v", err)
	}

	mu.Lock()
	finalLabels := append([]string(nil), issueLabels...)
	commentCount := len(issueComments)
	created := append([]string(nil), createdREST...)
	mu.Unlock()

	if !slices.Contains(finalLabels, github.LabelTaskImplement) || !slices.Contains(finalLabels, github.LabelStatusTodo) ||
		!slices.Contains(finalLabels, "area:github") || slices.Contains(finalLabels, github.LabelStatusBlock) {
		t.Fatalf("unexpected final labels after HTTP/2 lifecycle: %v", finalLabels)
	}
	if commentCount != 2 {
		t.Fatalf("expected exactly 2 comments (block + unblock), got %d", commentCount)
	}
	for _, wantCreated := range []string{github.LabelTaskImplement, github.LabelStatusTodo, github.LabelStatusInProgress} {
		if !slices.Contains(created, wantCreated) {
			t.Fatalf("expected missing label %q to be created via REST, created=%v", wantCreated, created)
		}
	}
}
