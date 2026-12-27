package question

import (
	"strconv"
	"time"
)

// The locks of the AI jobs on questions (see aigen.Locker): one generation
// per workbench, and one regeneration per question, so that a double click
// cannot ask the AI twice.

// generationLockTTL and regenerationLockTTL are the longest a lock lasts. A
// job gives its lock back when it ends: the expiry only frees a lock whose
// server stopped in the middle. Each is longer than its job can take
// (generateBudget and saveTimeout together), so a lock never expires while
// its job runs.
const (
	generationLockTTL   = 3 * time.Minute
	regenerationLockTTL = 2 * time.Minute
)

// generationLockKey is the name of the lock of a workbench's generation.
func generationLockKey(workbenchID int64) string {
	return "ai:gen:workbench:" + strconv.FormatInt(workbenchID, 10)
}

// regenerationLockKey is the name of the lock of a question's regeneration.
func regenerationLockKey(questionID int64) string {
	return "ai:regen:question:" + strconv.FormatInt(questionID, 10)
}
