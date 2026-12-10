package hooks

import (
	"github.com/heptiolabs/healthcheck"
	"github.com/labstack/echo-contrib/prometheus"
	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/rs/zerolog/log"
	"github.com/zapier/tfbuddy/internal/config"
	"github.com/zapier/tfbuddy/pkg/hooks_stream"
	"github.com/zapier/tfbuddy/pkg/vcs/github"
	"github.com/ziflex/lecho/v3"
	"go.opentelemetry.io/contrib/instrumentation/github.com/labstack/echo/otelecho"

	"github.com/zapier/tfbuddy/pkg/gitlab_hooks"
	tfnats "github.com/zapier/tfbuddy/pkg/nats"
	"github.com/zapier/tfbuddy/pkg/runner"
	"github.com/zapier/tfbuddy/pkg/runstream"
	"github.com/zapier/tfbuddy/pkg/tfc_api"
	"github.com/zapier/tfbuddy/pkg/tfc_hooks"
	ghHooks "github.com/zapier/tfbuddy/pkg/vcs/github/hooks"
	"github.com/zapier/tfbuddy/pkg/vcs/gitlab"
)

func StartServer(cfg config.Config) {
	e := echo.New()
	e.HideBanner = true
	e.Use(middleware.Recover())
	e.Logger = lecho.New(log.Logger)
	// Enable metrics middleware
	p := prometheus.NewPrometheus("echo", nil)
	p.Use(e)

	// add routes
	health := healthcheck.NewHandler()
	e.GET("/ready", echo.WrapHandler(health))
	e.GET("/live", echo.WrapHandler(health))

	// setup NATS client & streams
	nc := tfnats.Connect(cfg)
	js, err := nc.JetStream(nats.PublishAsyncMaxPending(256))
	if err != nil {
		log.Fatal().Err(err).Msg("could not create Jetstream context")
	}
	// The queue consumers use nats.go's newer jetstream API.
	jsc, err := jetstream.New(nc)
	if err != nil {
		log.Fatal().Err(err).Msg("could not create JetStream client")
	}

	hs := hooks_stream.NewHooksStream(nc)
	rs := runstream.NewStream(js, jsc, cfg.JetStreamDedupWindow)
	health.AddReadinessCheck("nats-connection", tfnats.HealthcheckFn(nc))
	health.AddLivenessCheck("nats-connection", tfnats.HealthcheckFn(nc))
	health.AddLivenessCheck("runstream-streams", rs.HealthCheck)
	health.AddLivenessCheck("hook-stream", hs.HealthCheck)

	// setup API clients
	gl := gitlab.NewGitlabClient(cfg)
	gh := github.NewGithubClient(cfg)
	tfc := tfc_api.NewTFCClient()
	// GitLab gets runner mode when it is enabled; everything else, and
	// GitLab without it, gets the Terraform Cloud client unchanged.
	gitlabTFC := gitlabAPIClient(cfg, tfc, gl, rs, js)

	hooksGroup := e.Group("/hooks")

	// add otel middleware to hooks group
	hooksGroup.Use(otelecho.Middleware("tfbuddy"))

	// Webhook bodies are not logged: they carry whole merge request, comment
	// and run payloads. The request logger below records method, path and
	// status.
	logConfig := middleware.DefaultLoggerConfig
	hooksGroup.Use(middleware.LoggerWithConfig(logConfig))

	//
	// Github
	//
	githubHooksHandler := ghHooks.NewGithubHooksHandler(cfg, gh, tfc, rs, js, jsc)
	hooksGroup.POST("/github/events", githubHooksHandler.Handler)

	//
	// Gitlab
	//
	gitlabGroupHandler := gitlab_hooks.NewGitlabHooksHandler(cfg, gl, gitlabTFC, rs, js, jsc)
	hooksGroup.POST("/gitlab/group", gitlabGroupHandler.GroupHandler())
	hooksGroup.POST("/gitlab/project", gitlabGroupHandler.ProjectHandler())

	//
	// Terraform Cloud
	//
	hooksGroup.POST("/tfc/run_task", tfc_hooks.RunTaskHandler)
	// Run Notifications Handler
	// The run polling consumer lives here too, so it needs runner mode's
	// client to poll runner pipelines. Notifications only carry TFC run IDs,
	// which it sends to Terraform Cloud.
	notifHandler := tfc_hooks.NewNotificationHandler(gitlabTFC, rs)
	hooksGroup.POST("/tfc/notification", notifHandler.Handler())

	// Github Run Events Processor
	ghep := github.NewRunEventsWorker(cfg, gh, rs, tfc)
	defer ghep.Close()

	// Gitlab Run Events Processor
	grsp := gitlab.NewRunStatusProcessor(cfg, gl, rs, gitlabTFC)
	defer grsp.Close()

	if err := e.Start(":8080"); err != nil {
		log.Fatal().Err(err).Msg("could not start hooks server")
	}

}

// gitlabAPIClient returns the Terraform Cloud client for the GitLab side, a
// runner.Router in front of it when runner mode is enabled. When it is not,
// it returns tfc itself, so nothing about TFBuddy changes.
func gitlabAPIClient(cfg config.Config, tfc tfc_api.ApiClient, gl *gitlab.GitlabClient, rs runstream.StreamClient, js nats.JetStreamContext) tfc_api.ApiClient {
	settings := runner.NewSettings(cfg)
	if !settings.Enabled {
		return tfc
	}
	if gl == nil {
		log.Error().Msg("runner mode is enabled but there is no GitLab client; runner mode is off")
		return tfc
	}
	locks, err := runner.NewNATSLockStore(js)
	if err != nil {
		// Plans still work; applies are refused rather than run unlocked.
		log.Error().Err(err).Msg("runner mode could not set up its lock bucket; runner applies will be refused")
		locks = runner.UnavailableLockStore{Err: err}
	}
	// Apply pipelines are created only by the apply-only identity. Without
	// it plans still work and every apply is refused.
	var apply runner.PipelineCreator
	if a, err := gl.RunnerApplyAPI(cfg.RunnerApplyGitlabToken); err != nil {
		log.Error().Err(err).Msg("runner mode has no apply identity; runner applies will be refused")
	} else {
		apply = a
	}
	log.Info().Strs("workspaces", settings.Workspaces).Dur("pipelineTimeout", settings.PipelineTimeout).
		Bool("applyIdentity", apply != nil).Msg("runner mode is enabled")
	return runner.NewRouter(tfc, runner.NewClient(gl.RunnerAPI(), apply, rs, settings), locks, settings)
}
