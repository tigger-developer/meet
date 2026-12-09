// ABOUTME: Entry point for one transfer retry poll.
package server

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
)

// PollTransfers checks this configuration's persisted work.
func PollTransfers(cfg Config) error {
	if cfg.NotificationRecipient == "" {
		return nil
	}
	if !bareMailbox(cfg.NotificationRecipient) {
		return errors.New("invalid recording notification recipient")
	}
	entries, err := os.ReadDir(filepath.Join(transferRoot(cfg), "jobs"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var stats pollStats
	var failures error
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if err := runTransfer(cfg, entry.Name(), &stats); err != nil {
			failures = errors.Join(failures, fmt.Errorf("transfer %s: %w", entry.Name(), err))
		}
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	logger.Info("transfer poll", "attempts", stats.Attempts, "submissions", stats.Submitted, "failures", stats.Failures, "inspection", stats.Inspection)
	return failures
}
