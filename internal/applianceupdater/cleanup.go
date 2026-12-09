package applianceupdater

import (
	"context"

	"go.uber.org/zap"
)

// attemptName builds the temporary local names an attempt pins in image storage.
func attemptName(kind, id string) string {
	return "localhost/oma-upgrade-" + kind + ":" + id
}

// cleanupNames removes the names a resolved attempt pinned. Removing the
// obsolete image's last name deletes the image; names on the selected image
// only untag it because the service tag always remains.
func (c *Coordinator) cleanupNames(ctx context.Context, attempt Journal) error {
	for _, kind := range []string{"load", "previous", "candidate"} {
		if err := c.Runtime.Remove(ctx, attemptName(kind, attempt.AttemptID)); err != nil {
			return err
		}
	}
	return nil
}

// reclaim frees the storage of a resolved attempt without changing its
// upgrade result. Failures are reported separately and retried on the next
// update or boot; removal ignores names that are already gone.
func (c *Coordinator) reclaim(ctx context.Context, attempt *Journal) {
	if attempt == nil || !attempt.Reported || !attempt.Phase.allowsStartup() {
		// Unresolved attempts keep every image rollback and recovery may need.
		return
	}
	if err := c.cleanupNames(ctx, *attempt); err != nil {
		zap.S().Named("appliance_updater").Warnw("obsolete image cleanup failed; will retry on the next update or boot",
			"attempt", attempt.AttemptID, "error", err)
	}
}

// discardName drops a temporary image name a published result no longer needs.
func (c *Coordinator) discardName(ctx context.Context, name string) {
	if err := c.Runtime.Remove(ctx, name); err != nil {
		zap.S().Named("appliance_updater").Warnw("removing temporary image name failed", "name", name, "error", err)
	}
}
