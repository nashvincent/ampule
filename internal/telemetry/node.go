package telemetry

import (
	"context"
	"errors"
	"net"
	"net/http"
	"time"

	"github.com/ampule-project/ampule/internal/checkpointartifact"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

type NodeMetrics struct {
	registry           *prometheus.Registry
	checkpointDuration *prometheus.HistogramVec
	cacheAccess        *prometheus.CounterVec
	gcRuns             *prometheus.CounterVec
	gcDeletedBytes     prometheus.Counter
	gcDeletedFiles     prometheus.Counter
	cacheBytes         prometheus.Gauge
}

func NewNode() *NodeMetrics {
	registry := prometheus.NewRegistry()
	metrics := &NodeMetrics{
		registry: registry,
		checkpointDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: "ampule", Subsystem: "node", Name: "checkpoint_operation_duration_seconds",
			Help:    "Checkpoint upload and restore duration by bounded outcome.",
			Buckets: []float64{0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300, 600},
		}, []string{"operation", "outcome"}),
		cacheAccess: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "ampule", Subsystem: "node", Name: "checkpoint_cache_access_total",
			Help: "Checkpoint cache access outcomes by artifact kind.",
		}, []string{"artifact", "outcome"}),
		gcRuns: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "ampule", Subsystem: "node", Name: "checkpoint_cache_gc_runs_total",
			Help: "Checkpoint cache garbage-collection runs by trigger and outcome.",
		}, []string{"trigger", "outcome"}),
		gcDeletedBytes: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: "ampule", Subsystem: "node", Name: "checkpoint_cache_gc_deleted_bytes_total",
			Help: "Bytes removed from the node-local checkpoint cache.",
		}),
		gcDeletedFiles: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: "ampule", Subsystem: "node", Name: "checkpoint_cache_gc_deleted_files_total",
			Help: "Files removed from the node-local checkpoint cache.",
		}),
		cacheBytes: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: "ampule", Subsystem: "node", Name: "checkpoint_cache_bytes",
			Help: "Logical bytes currently retained in the node-local checkpoint cache.",
		}),
	}
	registry.MustRegister(metrics.checkpointDuration, metrics.cacheAccess, metrics.gcRuns,
		metrics.gcDeletedBytes, metrics.gcDeletedFiles, metrics.cacheBytes)
	return metrics
}

func (m *NodeMetrics) ObserveCheckpointOperation(operation, outcome string, duration time.Duration) {
	if (operation != "upload" && operation != "restore") || (outcome != "success" && outcome != "error") {
		return
	}
	m.checkpointDuration.WithLabelValues(operation, outcome).Observe(duration.Seconds())
}

func (m *NodeMetrics) ObserveCheckpointCacheAccess(artifact, outcome string) {
	if (artifact != "manifest" && artifact != "blob" && artifact != "other") ||
		(outcome != "hit" && outcome != "miss" && outcome != "repair" && outcome != "error") {
		return
	}
	m.cacheAccess.WithLabelValues(artifact, outcome).Inc()
}

func (m *NodeMetrics) ObserveCacheGC(trigger string, result checkpointartifact.GCResult, err error) {
	if trigger != "startup" && trigger != "periodic" {
		return
	}
	outcome := "no_pressure"
	if err != nil {
		outcome = "error"
	} else if result.Shortfall {
		outcome = "shortfall"
	} else if result.Pressure {
		outcome = "success"
	}
	m.gcRuns.WithLabelValues(trigger, outcome).Inc()
	if result.DeletedBytes > 0 {
		m.gcDeletedBytes.Add(float64(result.DeletedBytes))
	}
	if result.DeletedFiles > 0 {
		m.gcDeletedFiles.Add(float64(result.DeletedFiles))
	}
	m.cacheBytes.Set(float64(result.AfterBytes))
}

func (m *NodeMetrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{EnableOpenMetrics: true})
}

// Start serves node metrics on an already validated loopback address. It
// listens synchronously so a node never registers if its observability socket
// cannot be created.
func (m *NodeMetrics) Start(ctx context.Context, address string) (func(), error) {
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", m.Handler())
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 70 * time.Second}
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			_ = listener.Close()
		}
	}()
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
	}()
	return func() { _ = server.Close() }, nil
}
