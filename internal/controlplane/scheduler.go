package controlplane

import (
	"context"
	"errors"
	"time"

	"github.com/ampule-project/ampule/internal/store/postgres"
)

func (s *Server) RunScheduler(ctx context.Context) {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		for {
			err := s.store.ScheduleOne(ctx)
			if errors.Is(err, postgres.ErrNoWork) || errors.Is(err, context.Canceled) {
				break
			}
			if err != nil {
				s.logger.Error("scheduler iteration failed", "error", err)
				break
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
