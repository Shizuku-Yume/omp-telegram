package omp

import (
	"context"
	"errors"
	"log/slog"
	"strings"
)

// StartModelTask runs a single explicit selection in a fresh, non-persistent
// session. Keep the workspace, configured tools, permissions and overlays.
func StartModelTask(ctx context.Context, cfg Config, selector string, log *slog.Logger) (*Client, error) {
	for _, arg := range cfg.Args {
		name, _, _ := strings.Cut(arg, "=")
		switch name {
		case "--goal", "--fork", "--plan-yolo-into", "--prewalk-into":
			return nil, errors.New("omp: incompatible standalone task preset")
		}
	}
	cfg.Args = defaultModelArgs(cfg.Args)
	cfg.Args[1] = selector
	cfg.NoSession = true
	return Start(ctx, cfg, log)
}
