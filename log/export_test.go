package log

import (
	"context"
	"time"

	"github.com/david-aggeler/keel/log/retention"
)

// NewForTest exposes deterministic construction inputs to the external test
// package without adding them to Config's public API.
func NewForTest(
	cfg Config,
	now func() time.Time,
	apply func(context.Context, retention.Policy, []retention.FileSet) retention.Report,
) (*Logger, error) {
	return newLogger(cfg, now, apply)
}
