package workspace

// ActionStatus describes the planned or executed outcome for workspace asset operations
// (onboarding files and managed stage skills).
type ActionStatus string

const (
	StatusCreated   ActionStatus = "created"
	StatusMerged    ActionStatus = "merged"
	StatusUpdated   ActionStatus = "updated"
	StatusSkipped   ActionStatus = "skipped"
	StatusUnchanged ActionStatus = "unchanged"
	StatusConflict  ActionStatus = "conflict"
	StatusRemoved   ActionStatus = "removed"
	StatusAbsent    ActionStatus = "absent"
)
