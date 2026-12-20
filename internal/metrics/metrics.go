package metrics

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var (
	// TasksTotal counts total tasks processed by status.
	TasksTotal = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Name: "codeforge_tasks_total",
			Help: "Total number of tasks processed",
		},
		[]string{"status"},
	)

	// TaskDuration tracks session execution duration in seconds.
	TaskDuration = promauto.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "codeforge_tasks_duration_seconds",
			Help:    "Task execution duration in seconds",
			Buckets: []float64{10, 30, 60, 120, 300, 600, 1800},
		},
		[]string{"status"},
	)

	// TasksInProgress tracks the number of currently executing tasks.
	TasksInProgress = promauto.NewGauge(
		prometheus.GaugeOpts{
			Name: "codeforge_tasks_in_progress",
			Help: "Number of tasks currently in progress",
		},
	)

	// QueueDepth tracks the number of tasks waiting in queue.
	QueueDepth = promauto.NewGauge(
		prometheus.GaugeOpts{
			Name: "codeforge_queue_depth",
			Help: "Number of tasks waiting in queue",
		},
	)

	// WorkersActive tracks the number of active workers.
	WorkersActive = promauto.NewGauge(
		prometheus.GaugeOpts{
			Name: "codeforge_workers_active",
			Help: "Number of active workers",
		},
	)

	// WorkersTotal tracks the total number of workers.
	WorkersTotal = promauto.NewGauge(
		prometheus.GaugeOpts{
			Name: "codeforge_workers_total",
			Help: "Total number of workers",
		},
	)

	// WebhookDeliveries counts webhook delivery attempts.
	WebhookDeliveries = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Name: "codeforge_webhook_deliveries_total",
			Help: "Total number of webhook delivery attempts",
		},
		[]string{"status"},
	)

	// HTTPRequests counts total HTTP requests.
	HTTPRequests = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Name: "codeforge_http_requests_total",
			Help: "Total number of HTTP requests",
		},
		[]string{"method", "path", "status"},
	)

	// HTTPDuration tracks HTTP request duration.
	HTTPDuration = promauto.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "codeforge_http_request_duration_seconds",
			Help:    "HTTP request duration in seconds",
			Buckets: []float64{0.01, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5},
		},
		[]string{"method", "path"},
	)

	// ReviewParseFailures counts review output parse failures.
	ReviewParseFailures = promauto.NewCounter(
		prometheus.CounterOpts{
			Name: "codeforge_review_parse_failures_total",
			Help: "Total number of review output parse failures",
		},
	)

	// TokensTotal counts AI tokens consumed per CLI and direction (input|output).
	TokensTotal = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Name: "codeforge_tokens_total",
			Help: "Total number of AI tokens consumed",
		},
		[]string{"cli", "direction"},
	)

	// CostUSDTotal accumulates the estimated AI cost in USD per CLI.
	CostUSDTotal = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Name: "codeforge_cost_usd_total",
			Help: "Total estimated AI cost in USD",
		},
		[]string{"cli"},
	)
)

var (
	// AdmissionDeferred counts dequeue attempts held back by host pressure.
	AdmissionDeferred = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Name: "codeforge_admission_deferred_total",
			Help: "Dequeue attempts deferred because the host was over an admission threshold",
		},
		[]string{"reason"},
	)

	// CapacityInUse tracks the weighted capacity units taken by running sessions.
	CapacityInUse = promauto.NewGauge(
		prometheus.GaugeOpts{
			Name: "codeforge_capacity_in_use",
			Help: "Weighted capacity units currently taken by sessions",
		},
	)

	// CapacityTotal tracks the weighted capacity budget of the worker pool.
	CapacityTotal = promauto.NewGauge(
		prometheus.GaugeOpts{
			Name: "codeforge_capacity_total",
			Help: "Weighted capacity budget of the worker pool",
		},
	)

	// TransientRetries counts sessions requeued after a provider rate limit,
	// overload or usage limit, by reason.
	TransientRetries = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Name: "codeforge_transient_retries_total",
			Help: "Sessions requeued with a delay after a transient provider error",
		},
		[]string{"reason"},
	)
)
