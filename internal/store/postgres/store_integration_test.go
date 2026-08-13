package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/ampule-project/ampule/internal/domain"
)

const integrationDatabaseEnv = "AMPULE_TEST_DATABASE_URL"

func TestCreateSessionConcurrentIdempotencyPostgres(t *testing.T) {
	store := openIntegrationStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	binding := &domain.ModelBinding{
		RouteID: "claude-local", Revision: "sha256:test", Protocol: "anthropic-messages",
		DefaultModel: "sonnet", AllowedModels: []string{"sonnet"},
	}
	const workers = 16
	start := make(chan struct{})
	results := make(chan struct {
		session domain.AgentSession
		err     error
	}, workers)
	var group sync.WaitGroup
	for index := 0; index < workers; index++ {
		group.Add(1)
		go func(index int) {
			defer group.Done()
			<-start
			session, err := store.CreateSession(ctx, fmt.Sprintf("ses_concurrent_%02d", index), "concurrent-create-token", "claude-code", binding)
			results <- struct {
				session domain.AgentSession
				err     error
			}{session, err}
		}(index)
	}
	close(start)
	group.Wait()
	close(results)

	winningID := ""
	for result := range results {
		if result.err != nil {
			t.Fatalf("concurrent CreateSession returned error: %v", result.err)
		}
		if winningID == "" {
			winningID = result.session.ID
		}
		if result.session.ID != winningID {
			t.Fatalf("idempotent creates returned %q and %q", winningID, result.session.ID)
		}
	}

	different := *binding
	different.Revision = "sha256:different"
	if _, err := store.CreateSession(ctx, "ses_conflict", "concurrent-create-token", "claude-code", &different); !errors.Is(err, ErrConflict) {
		t.Fatalf("different binding error = %v, want ErrConflict", err)
	}
}

func TestScheduleOneSkipsAndReportsLegacyNullBindingPostgres(t *testing.T) {
	store := openIntegrationStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	legacy, err := store.CreateSession(ctx, "ses_legacy", "legacy-token", "claude-code", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateRequest(ctx, "req_legacy", legacy.ID, "legacy-request-token", []byte(`{"message":"legacy"}`)); err != nil {
		t.Fatal(err)
	}
	raw, err := store.CreateSession(ctx, "ses_raw", "raw-token", "raw-process", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateRequest(ctx, "req_raw", raw.ID, "raw-request-token", []byte(`{"argv":["true"]}`)); err != nil {
		t.Fatal(err)
	}
	if err := store.RegisterNode(ctx, NodeRegistration{
		ID: "node_test", Pool: "local", Architecture: "arm64", Capacity: []byte(`{"max_microvms":1}`),
	}); err != nil {
		t.Fatal(err)
	}

	if err := store.ScheduleOne(ctx); err != nil {
		t.Fatalf("valid raw request was blocked by legacy session: %v", err)
	}
	if err := store.ScheduleOne(ctx); !errors.Is(err, ErrLegacyModelBinding) {
		t.Fatalf("legacy scheduling error = %v, want ErrLegacyModelBinding", err)
	}
	legacyRequest, err := store.GetRequest(ctx, legacy.ID, "req_legacy")
	if err != nil {
		t.Fatal(err)
	}
	if legacyRequest.AttemptID != "" || legacyRequest.State != domain.RequestAccepted {
		t.Fatalf("legacy request was mutated: %#v", legacyRequest)
	}
}

func openIntegrationStore(t *testing.T) *Store {
	t.Helper()
	databaseURL := os.Getenv(integrationDatabaseEnv)
	if databaseURL == "" {
		t.Skipf("set %s to run PostgreSQL integration tests", integrationDatabaseEnv)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)

	admin, err := sql.Open("pgx", databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close() })
	schema := fmt.Sprintf("ampule_test_%d_%d", os.Getpid(), time.Now().UnixNano())
	if _, err := admin.ExecContext(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatalf("create integration schema: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanupCancel()
		_, _ = admin.ExecContext(cleanupCtx, `DROP SCHEMA `+schema+` CASCADE`)
	})

	parsed, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	query := parsed.Query()
	query.Set("search_path", schema)
	parsed.RawQuery = query.Encode()
	store, err := Open(ctx, parsed.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate integration schema: %v", err)
	}
	return store
}
