package runner

import "github.com/prometheus/client_golang/prometheus"

// Runner runs have their own metrics and must not move the Terraform Cloud run
// metrics.
var (
	pipelinesCreated = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "tfbuddy_runner_pipelines_created",
		Help: "Count of runner pipelines TFBuddy created, by action",
	}, []string{"action"})
	pipelinesCanceled = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "tfbuddy_runner_pipelines_canceled",
		Help: "Count of runner pipelines TFBuddy canceled because GitLab created them on another commit, by action",
	}, []string{"action"})
	runsFinished = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "tfbuddy_runner_runs_finished",
		Help: "Count of runner run events with a final status, by action and status",
	}, []string{"action", "status"})
)

func init() {
	prometheus.MustRegister(pipelinesCreated, pipelinesCanceled, runsFinished)
}

// RecordRunFinished counts a runner run event with a final status.
func RecordRunFinished(action, status string) {
	runsFinished.WithLabelValues(action, status).Inc()
}
