package applianceupdater

import (
	"context"
	"regexp"
	"strings"

	"go.uber.org/zap"
)

// upgradeNamePrefix matches every temporary name an attempt pins in image storage.
const upgradeNamePrefix = "localhost/oma-upgrade-"

// applyArchive only ever generates 32 hex characters, so names in other
// formats were not created by this package and stay with their creator.
var generatedAttemptID = regexp.MustCompile(`^[0-9a-f]{32}$`)

// attemptName builds the temporary local names an attempt pins in image storage.
func attemptName(kind, id string) string {
	return upgradeNamePrefix + kind + ":" + id
}

// parseUpgradeName splits a temporary name this package created. Names that
// do not match the exact kinds and attempt format are left untouched.
func parseUpgradeName(name string) (kind, id string, ok bool) {
	value, ok := strings.CutPrefix(name, upgradeNamePrefix)
	if !ok {
		return "", "", false
	}
	kind, id, ok = strings.Cut(value, ":")
	if !ok {
		return "", "", false
	}
	switch kind {
	case "load", "previous", "candidate":
	default:
		return "", "", false
	}
	if !generatedAttemptID.MatchString(id) {
		return "", "", false
	}
	return kind, id, true
}

// discardName drops a temporary image name a published result no longer needs.
func (c *Coordinator) discardName(ctx context.Context, name string) {
	if err := c.Runtime.Remove(ctx, name); err != nil {
		zap.S().Named("appliance_updater").Warnw("removing temporary image name failed", "name", name, "error", err)
	}
}

// reclaimAll scans image storage for leftover upgrade names and drops every
// one the active attempt no longer needs. Unreported attempts — including
// unresolved recovery — keep their names; resolved attempts are cleaned by
// the scan, and unchanged or rejected uploads leave no journal, so their
// leftovers are only caught here. Removal ignores names that are already
// gone, so a failed or interrupted cleanup is safely retried.
func (c *Coordinator) reclaimAll(ctx context.Context, attempt *Journal) {
	keep := ""
	if attempt != nil && !attempt.Reported {
		keep = attempt.AttemptID
	}
	names, err := c.Runtime.UpgradeNames(ctx)
	if err != nil {
		zap.S().Named("appliance_updater").Warnw("listing leftover image names for cleanup", "error", err)
		return
	}
	for _, name := range names {
		if _, id, ok := parseUpgradeName(name); ok && id != keep {
			c.discardName(ctx, name)
		}
	}
}
