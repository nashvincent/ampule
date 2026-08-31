package controlplane

import (
	"context"
	"errors"
	"time"

	"github.com/ampule-project/ampule/internal/store/postgres"
)

func (s *Server) RunScheduler(ctx context.Context) {
	ticker := time.NewTicker(250 * time.Millisecond)
	reconciler := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	defer reconciler.Stop()
	for {
		for {
			err := s.store.ScheduleOne(ctx)
			if errors.Is(err, postgres.ErrNoWork) || errors.Is(err, context.Canceled) {
				if s.metrics != nil && errors.Is(err, postgres.ErrNoWork) {
					s.metrics.ObserveScheduler("no_work")
				}
				break
			}
			if err != nil {
				if s.metrics != nil {
					s.metrics.ObserveScheduler("error")
				}
				s.logger.Error("scheduler iteration failed", "error", err)
				break
			}
			if s.metrics != nil {
				s.metrics.ObserveScheduler("scheduled")
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-reconciler.C:
			if _, err := s.store.CleanupEnrollmentChallenges(ctx, time.Now().Add(-5*time.Minute), 1000); err != nil && !errors.Is(err, context.Canceled) {
				s.logger.Error("enrollment challenge cleanup failed", "error", err)
			}
			for {
				err := s.store.ReconcileOneExpiredRequest(ctx, time.Now().Add(-s.maxRequestRuntime))
				if errors.Is(err, postgres.ErrNoWork) || errors.Is(err, context.Canceled) {
					break
				}
				if err != nil {
					s.logger.Error("expired request reconciliation failed", "error", err)
					break
				}
			}
			for {
				err := s.store.ReconcileOneStaleNode(ctx, time.Now().Add(-45*time.Second))
				if errors.Is(err, postgres.ErrNoWork) || errors.Is(err, context.Canceled) {
					break
				}
				if err != nil {
					s.logger.Error("stale execution node reconciliation failed", "error", err)
					break
				}
			}
			for {
				err := s.store.ReconcileOneStaleIdleNode(ctx, time.Now().Add(-45*time.Second))
				if errors.Is(err, postgres.ErrNoWork) || errors.Is(err, context.Canceled) {
					break
				}
				if err != nil {
					s.logger.Error("stale idle execution node reconciliation failed", "error", err)
					break
				}
			}
		}
	}
}
