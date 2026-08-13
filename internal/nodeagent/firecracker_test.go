package nodeagent

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"testing"
	"time"
)

func TestTerminalEventReleasesAttemptBeforeReporting(t *testing.T) {
	server, client := net.Pipe()
	defer client.Close()

	released := make(chan bool, 1)
	manager := &Manager{logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	run := &microVMRun{
		attemptID: "att_test",
		requestID: "req_test",
		conn:      server,
		reader:    bufio.NewReader(server),
		done:      make(chan struct{}),
	}
	manager.active = run
	manager.reporter = func(_ context.Context, _ string, _ json.RawMessage) error {
		manager.mu.Lock()
		defer manager.mu.Unlock()
		released <- manager.active == nil
		return nil
	}

	go manager.readEvents(run)
	if _, err := client.Write([]byte(`{"sequence":1,"event":"run.exited","exit_code":0}` + "\n")); err != nil {
		t.Fatalf("write terminal event: %v", err)
	}

	select {
	case wasReleased := <-released:
		if !wasReleased {
			t.Fatal("attempt was still active when terminal event was reported")
		}
	case <-time.After(time.Second):
		t.Fatal("terminal event was not reported")
	}

	select {
	case <-run.done:
	case <-time.After(time.Second):
		t.Fatal("attempt cleanup did not finish")
	}
}
