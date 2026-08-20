package telemetry

import (
	"context"
	"math"
	"net/http"
	"time"

	"github.com/ampule-project/ampule/internal/capacity"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

type capacityStore interface {
	CapacitySnapshot(context.Context) (capacity.Snapshot, error)
	LifecycleDurations(context.Context) ([]capacity.PhaseDuration, error)
}

type ControlMetrics struct {
	registry  *prometheus.Registry
	scheduler *prometheus.CounterVec
}

func NewControl(store capacityStore) *ControlMetrics {
	registry := prometheus.NewRegistry()
	scheduler := prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: "ampule",
		Subsystem: "scheduler",
		Name:      "iterations_total",
		Help:      "Scheduler iterations by bounded outcome.",
	}, []string{"outcome"})
	registry.MustRegister(newCapacityCollector(store), scheduler)
	return &ControlMetrics{registry: registry, scheduler: scheduler}
}

func (m *ControlMetrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{EnableOpenMetrics: true})
}

func (m *ControlMetrics) ObserveScheduler(outcome string) {
	switch outcome {
	case "scheduled", "no_work", "error":
		m.scheduler.WithLabelValues(outcome).Inc()
	}
}

type capacityCollector struct {
	store             capacityStore
	collectionSuccess *prometheus.Desc
	queuedRequests    *prometheus.Desc
	oldestQueueAge    *prometheus.Desc
	attempts          *prometheus.Desc
	nodes             *prometheus.Desc
	registeredSlots   *prometheus.Desc
	eligibleSlots     *prometheus.Desc
	phaseDuration     *prometheus.Desc
}

func newCapacityCollector(store capacityStore) *capacityCollector {
	labels := []string{"execution_pool", "execution_profile"}
	return &capacityCollector{
		store: store,
		collectionSuccess: prometheus.NewDesc(
			"ampule_capacity_collection_success", "Whether the latest database-backed capacity collection succeeded.", nil, nil),
		queuedRequests: prometheus.NewDesc(
			"ampule_queued_requests", "Durably accepted requests waiting for compatible execution capacity.", labels, nil),
		oldestQueueAge: prometheus.NewDesc(
			"ampule_oldest_queued_request_age_seconds", "Age of the oldest durably accepted request.", labels, nil),
		attempts: prometheus.NewDesc(
			"ampule_execution_attempts", "Execution attempts in an active lifecycle phase.", append(labels, "state"), nil),
		nodes: prometheus.NewDesc(
			"ampule_execution_nodes", "Registered execution nodes by state.", append(labels, "state"), nil),
		registeredSlots: prometheus.NewDesc(
			"ampule_registered_slots", "Total slots advertised by registered execution nodes.", labels, nil),
		eligibleSlots: prometheus.NewDesc(
			"ampule_immediately_eligible_slots", "Slots immediately eligible for placement.", labels, nil),
		phaseDuration: prometheus.NewDesc(
			"ampule_lifecycle_phase_duration_seconds", "Database-backed cumulative lifecycle phase durations; use max across API replicas.", append(labels, "phase"), nil),
	}
}

func (c *capacityCollector) Describe(output chan<- *prometheus.Desc) {
	output <- c.collectionSuccess
	output <- c.queuedRequests
	output <- c.oldestQueueAge
	output <- c.attempts
	output <- c.nodes
	output <- c.registeredSlots
	output <- c.eligibleSlots
	output <- c.phaseDuration
}

func (c *capacityCollector) Collect(output chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	snapshot, err := c.store.CapacitySnapshot(ctx)
	if err != nil {
		output <- prometheus.MustNewConstMetric(c.collectionSuccess, prometheus.GaugeValue, 0)
		return
	}
	durations, err := c.store.LifecycleDurations(ctx)
	if err != nil {
		output <- prometheus.MustNewConstMetric(c.collectionSuccess, prometheus.GaugeValue, 0)
		return
	}
	output <- prometheus.MustNewConstMetric(c.collectionSuccess, prometheus.GaugeValue, 1)
	for _, item := range snapshot.Items {
		labels := []string{item.ExecutionPool, item.ExecutionProfile}
		output <- prometheus.MustNewConstMetric(c.queuedRequests, prometheus.GaugeValue, float64(item.QueuedRequests), labels...)
		age := 0.0
		if item.OldestQueuedAt != nil {
			age = math.Max(0, snapshot.GeneratedAt.Sub(*item.OldestQueuedAt).Seconds())
		}
		output <- prometheus.MustNewConstMetric(c.oldestQueueAge, prometheus.GaugeValue, age, labels...)
		for state, count := range map[string]int64{
			"provisioning":  item.Attempts.Provisioning,
			"booting":       item.Attempts.Booting,
			"running":       item.Attempts.Running,
			"checkpointing": item.Attempts.Checkpointing,
		} {
			output <- prometheus.MustNewConstMetric(c.attempts, prometheus.GaugeValue, float64(count), item.ExecutionPool, item.ExecutionProfile, state)
		}
		for state, count := range map[string]int64{
			"ready": item.Nodes.Ready, "busy": item.Nodes.Busy,
			"draining": item.Nodes.Draining, "offline": item.Nodes.Offline,
		} {
			output <- prometheus.MustNewConstMetric(c.nodes, prometheus.GaugeValue, float64(count), item.ExecutionPool, item.ExecutionProfile, state)
		}
		output <- prometheus.MustNewConstMetric(c.registeredSlots, prometheus.GaugeValue, float64(item.RegisteredSlots), labels...)
		output <- prometheus.MustNewConstMetric(c.eligibleSlots, prometheus.GaugeValue, float64(item.ImmediatelyEligibleSlots), labels...)
	}
	for _, duration := range durations {
		output <- prometheus.MustNewConstHistogram(
			c.phaseDuration, duration.Count, duration.SumSeconds, duration.Buckets,
			duration.ExecutionPool, duration.ExecutionProfile, duration.Phase,
		)
	}
}
