package mcpserver

import (
	"context"
	"encoding/json"
	stderrors "errors"
	"log/slog"
	"reflect"
	"strconv"
	"time"

	"github.com/davidvanlaatum/dvgoutils/logging"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/david/jenkins-mcp/internal/audit"
	"github.com/david/jenkins-mcp/internal/config"
	apperrors "github.com/david/jenkins-mcp/internal/errors"
	jenkinsapi "github.com/david/jenkins-mcp/internal/jenkins/api"
	"github.com/david/jenkins-mcp/internal/jenkins/model"
	"github.com/david/jenkins-mcp/internal/selfupdate"
	jenkinstools "github.com/david/jenkins-mcp/internal/tools/jenkins"
	"github.com/david/jenkins-mcp/internal/updatecheck"
)

const (
	serverName         = "jenkins-mcp-server"
	serverTitle        = "Jenkins MCP Server"
	serverDescription  = "Inspect Jenkins jobs, builds, Pipelines, logs, tests, issues, artifacts, computers, executors, and queue state with guarded build actions."
	serverWebsiteURL   = "https://github.com/davidvanlaatum/jenkins-mcp"
	toolListTTLMs      = int(time.Hour / time.Millisecond)
	serverInstructions = "Call jenkins_get_capabilities before other tools to discover configured controllers, response limits, optional Jenkins plugin capabilities, mutation availability, and update notices. " +
		"For Pipeline builds, prefer jenkins_get_pipeline_node_log over jenkins_get_log when a stage or node is known. " +
		"For jenkins_watch_build and jenkins_watch_queue_item, prefer omitting waitTimeoutMs to use the configured default (2 minutes), or use longer waits such as 300000 ms when supported by the host (configured maximum defaults to 15 minutes). Shorten waits only for a known shorter host deadline or an observed host timeout; do not assume a 30-second limit. Watches return early on relevant changes. Pass the returned short state ID as lastState on subsequent calls. Build watches default to waiting for completion or required input; use waitFor=change for stage transitions. IDs require re-bootstrap after cache idle expiry, eviction, or server restart. Timeout responses omit snapshots; continue with the returned state ID."
)

type Dependencies struct {
	Config       config.Config
	Jenkins      map[string]*jenkinsapi.API
	Audit        *audit.Logger
	Version      string
	UpdateStatus func() updatecheck.Status
	SelfUpdate   func(context.Context, bool) (selfupdate.Result, error)
}
type Server struct {
	raw  *mcp.Server
	deps jenkinstools.Deps
}

func New(ctx context.Context, deps Dependencies) *Server {
	logger := logging.FromContext(ctx)
	s := &Server{
		raw: mcp.NewServer(
			&mcp.Implementation{
				Name:        serverName,
				Title:       serverTitle,
				Description: serverDescription,
				Version:     deps.Version,
				WebsiteURL:  serverWebsiteURL,
			},
			&mcp.ServerOptions{
				Logger:       logger,
				Instructions: serverInstructions,
				Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}},
			},
		),
		deps: jenkinstools.Deps{Config: deps.Config, Jenkins: deps.Jenkins, Audit: deps.Audit, UpdateStatus: deps.UpdateStatus, SelfUpdate: deps.SelfUpdate},
	}
	s.raw.AddReceivingMiddleware(cacheStaticToolList)
	s.register()
	return s
}
func (s *Server) Raw() *mcp.Server { return s.raw }

type toolErrorResponse struct {
	Error apperrors.Error `json:"error"`
}

func tool(name, title, description string, annotations *mcp.ToolAnnotations) *mcp.Tool {
	return &mcp.Tool{
		Name:        name,
		Title:       title,
		Description: description,
		Annotations: annotations,
	}
}

func readOnlyTool(name, title, description string) *mcp.Tool {
	return tool(name, title, description, &mcp.ToolAnnotations{ReadOnlyHint: true})
}

func additiveMutationTool(name, title, description string) *mcp.Tool {
	destructive := false
	return tool(name, title, description, &mcp.ToolAnnotations{DestructiveHint: &destructive})
}

func destructiveMutationTool(name, title, description string) *mcp.Tool {
	destructive := true
	return tool(name, title, description, &mcp.ToolAnnotations{DestructiveHint: &destructive})
}

func idempotentDestructiveMutationTool(name, title, description string) *mcp.Tool {
	t := destructiveMutationTool(name, title, description)
	t.Annotations.IdempotentHint = true
	return t
}

func cacheStaticToolList(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		result, err := next(ctx, method, req)
		if err != nil {
			return nil, err
		}
		if tools, ok := result.(*mcp.ListToolsResult); ok {
			tools.TTLMs = toolListTTLMs
			tools.CacheScope = "public"
		}
		return result, nil
	}
}

func addConfiguredTool[In, Out any](s *Server, tool *mcp.Tool, handler func(context.Context, In) (Out, error)) {
	addTool(s.raw, tool, s.deps.Config.Logging, handler)
}

func addTool[In, Out any](server *mcp.Server, tool *mcp.Tool, logConfig config.LoggingConfig, handler func(context.Context, In) (Out, error)) {
	toolWithOutputSchema := *tool
	if toolWithOutputSchema.OutputSchema == nil {
		// The SDK only infers output schemas when the handler returns typed Out.
		// This wrapper returns any so tool errors can keep their IsError result
		// instead of being overwritten by zero Out.
		toolWithOutputSchema.OutputSchema = inferOutputSchema[Out](tool.Name)
	}
	mcp.AddTool(server, &toolWithOutputSchema, func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
		logger := logging.FromContext(ctx).With("tool", tool.Name)
		ctx = logging.WithLogger(ctx, logger)
		started := time.Now()
		logPayloads := logConfig.ToolPayloads
		logCalls := logConfig.ToolCalls || logPayloads || logger.Enabled(ctx, slog.LevelDebug)
		if logCalls {
			var attrs []any
			if logPayloads {
				attrs = append(attrs, "arguments", requestPayload(req, in))
			}
			logToolCall(ctx, logConfig, "tool_call_started", attrs...)
		}
		out, err := handler(ctx, in)
		if err != nil {
			content, appErr := errorPayload(err)
			if logCalls {
				attrs := []any{
					"duration_ms", time.Since(started).Milliseconds(),
					"is_error", true,
					"error_code", appErr.Code,
					"error_message", appErr.Message,
					"response_bytes", len(content),
				}
				if logPayloads {
					attrs = append(attrs, "error_payload", string(content))
				}
				logToolCall(ctx, logConfig, "tool_call_finished", attrs...)
			}
			return errorResult(err), nil, nil
		}
		if logCalls {
			responsePayload := payloadBytes(out)
			attrs := []any{
				"duration_ms", time.Since(started).Milliseconds(),
				"is_error", false,
				"response_bytes", len(responsePayload),
			}
			if logPayloads {
				attrs = append(attrs, "response_payload", string(responsePayload))
			}
			logToolCall(ctx, logConfig, "tool_call_finished", attrs...)
		}
		return nil, out, nil
	})
}

func logToolCall(ctx context.Context, logConfig config.LoggingConfig, message string, attrs ...any) {
	logger := logging.FromContext(ctx)
	if logConfig.ToolCalls || logConfig.ToolPayloads {
		logger.InfoContext(ctx, message, attrs...)
		return
	}
	logger.DebugContext(ctx, message, attrs...)
}

func inferOutputSchema[Out any](toolName string) any {
	outputType := reflect.TypeFor[Out]()
	if outputType == reflect.TypeFor[any]() {
		return nil
	}
	if outputType.Kind() == reflect.Pointer {
		outputType = outputType.Elem()
	}
	outputSchema, err := jsonschema.ForType(outputType, nil)
	if err != nil {
		panic("infer output schema for " + toolName + ": " + err.Error())
	}
	return outputSchema
}

func errorResult(err error) *mcp.CallToolResult {
	content, _ := errorPayload(err)
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: string(content)}},
		IsError: true,
	}
}

func errorPayload(err error) ([]byte, apperrors.Error) {
	appErr := normalizeError(err)
	content, marshalErr := json.Marshal(toolErrorResponse{Error: appErr})
	if marshalErr != nil {
		content = []byte(`{"error":{"code":"jenkins_error","message":"failed to render error"}}`)
		appErr = apperrors.Error{Code: apperrors.CodeJenkins, Message: "failed to render error"}
	}
	return content, appErr
}

func payloadString(v any) string {
	return string(payloadBytes(v))
}

func requestPayload(req *mcp.CallToolRequest, fallback any) string {
	// Input values can contain passwords under arbitrary parameter names.
	// Redact before considering raw arguments, even with payload logging enabled.
	if in, ok := fallback.(jenkinstools.ProceedPipelineInputRequest); ok {
		return payloadString(struct {
			jenkinstools.PipelineInputRequest
			Parameters string `json:"parameters"`
		}{in.PipelineInputRequest, "[REDACTED]"})
	}
	if req != nil && req.Params != nil && req.Params.Arguments != nil {
		return string(req.Params.Arguments)
	}
	return payloadString(fallback)
}

func payloadBytes(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		return []byte(`{"marshalError":` + strconv.Quote(err.Error()) + `}`)
	}
	return b
}

func normalizeError(err error) apperrors.Error {
	var appErr *apperrors.Error
	if stderrors.As(err, &appErr) {
		return *appErr
	}
	if appErr, ok := apperrors.FromContext(err); ok {
		return *appErr
	}
	return apperrors.Error{Code: apperrors.CodeJenkins, Message: err.Error()}
}

func (s *Server) register() {
	addConfiguredTool(s, readOnlyTool("jenkins_get_capabilities", "Get Capabilities", "Discover configured Jenkins controllers, response limits, update-check status, optional capability warnings, capability discovery configuration, and whether mutating tools are enabled. If updates.updateAvailable is true, agents should notify the user using updates.notificationHint."), func(ctx context.Context, in jenkinstools.BaseRequest) (jenkinstools.CapabilitiesResponse, error) {
		return jenkinstools.Capabilities(ctx, s.deps, in)
	})
	addConfiguredTool(s, destructiveMutationTool("jenkins_update_server", "Update Server", "Download, verify, and install or stage the latest released jenkins-mcp-server binary. Disabled unless updates.selfUpdateEnabled is true."), func(ctx context.Context, in jenkinstools.UpdateServerRequest) (jenkinstools.UpdateServerResponse, error) {
		return jenkinstools.UpdateServer(ctx, s.deps, in)
	})
	addConfiguredTool(s, readOnlyTool("jenkins_resolve_build_url", "Resolve Build URL", "Resolve a Jenkins build URL to controller, job path, and build number."), func(ctx context.Context, in jenkinstools.ResolveBuildURLRequest) (jenkinstools.ResolveBuildURLResponse, error) {
		return jenkinstools.ResolveBuildURL(ctx, s.deps, in)
	})
	addConfiguredTool(s, readOnlyTool("jenkins_list_jobs", "List Jobs", "List Jenkins jobs at the controller root or within a folder. Supports cursor pagination, recursive traversal, and filters for case-insensitive nameContains, nameRegex, type, derived status, buildable, building, hasLastBuild, hasLastCompletedBuild, hasLastSuccessfulBuild, hasLastFailedBuild, hasWarningsNgIssues, hasCoverage, timestamp bounds such as lastBuildAfter, lastCompletedBuildBefore, lastSuccessfulBuildAfter, and lastFailedBuildAfter, plus lastCompletedBuild JUnit summaries via hasTests, hasFailedTests, and hasSkippedTests."), func(ctx context.Context, in jenkinstools.ListJobsRequest) (jenkinstools.ListJobsResponse, error) {
		return jenkinstools.ListJobs(ctx, s.deps, in)
	})
	addConfiguredTool(s, readOnlyTool("jenkins_get_job", "Get Job", "Get Jenkins job metadata, recent build references, and parameter definitions."), func(ctx context.Context, in jenkinstools.JobRequest) (jenkinstools.GetJobResponse, error) {
		return jenkinstools.GetJob(ctx, s.deps, in)
	})
	addConfiguredTool(s, readOnlyTool("jenkins_get_job_config", "Get Job Config", "Inspect Jenkins job configuration as a structured summary or best-effort redacted config.xml. Falls back to safe job metadata when config.xml is not readable, such as without Job Configure or Extended Read permissions."), func(ctx context.Context, in jenkinstools.JobConfigRequest) (jenkinstools.GetJobConfigResponse, error) {
		return jenkinstools.GetJobConfig(ctx, s.deps, in)
	})
	addConfiguredTool(s, readOnlyTool("jenkins_list_builds", "List Builds", "List recent builds for a Jenkins job with cursor pagination and filters for result, building, completed, startedAfter, startedBefore, durationMillisMin, durationMillisMax, estimatedDurationMillisMin, estimatedDurationMillisMax, keepLog, queueId, numberMin, numberMax, descriptionContains, and displayNameContains. Build summaries include result, description, displayName, id, queueId, estimatedDuration, and keepLog."), func(ctx context.Context, in jenkinstools.ListBuildsRequest) (jenkinstools.ListBuildsResponse, error) {
		return jenkinstools.ListBuilds(ctx, s.deps, in)
	})
	addConfiguredTool(s, readOnlyTool("jenkins_get_build", "Get Build", "Get build details including result, causes, parameters, artifacts, changes, and optional coverage summaries."), func(ctx context.Context, in jenkinstools.BuildRequest) (jenkinstools.GetBuildResponse, error) {
		return jenkinstools.GetBuild(ctx, s.deps, in)
	})
	addConfiguredTool(s, readOnlyTool("jenkins_get_log", "Get Log", "Read a bounded progressive console log chunk. For Pipeline builds, prefer jenkins_get_pipeline_node_log to fetch logs for specific stages."), func(ctx context.Context, in jenkinstools.GetLogRequest) (jenkinstools.GetLogResponse, error) {
		return jenkinstools.GetLog(ctx, s.deps, in)
	})
	addConfiguredTool(s, readOnlyTool("jenkins_search_log", "Search Log", "Search the progressive console log across bounded server-side pages and return matching lines with optional context."), func(ctx context.Context, in jenkinstools.SearchLogRequest) (jenkinstools.SearchLogResponse, error) {
		return jenkinstools.SearchLog(ctx, s.deps, in)
	})
	addConfiguredTool(s, readOnlyTool("jenkins_tail_log", "Tail Log", "Read the tail of a Jenkins console log using progressive log offsets."), func(ctx context.Context, in jenkinstools.TailLogRequest) (jenkinstools.TailLogResponse, error) {
		return jenkinstools.TailLog(ctx, s.deps, in)
	})
	addConfiguredTool(s, readOnlyTool("jenkins_get_test_report", "Get Test Report", "Fetch compact JUnit test summary and bounded test case metadata, with optional filters for status, suite name, case name, class name, and duration. Summary counts always describe the full Jenkins report; filters apply only to returned case metadata before limit. Exact className or caseName follow-up requests include failure details and stack traces for the returned cases."), func(ctx context.Context, in jenkinstools.TestReportRequest) (jenkinstools.TestReportResponse, error) {
		return jenkinstools.TestReport(ctx, s.deps, in)
	})
	addConfiguredTool(s, readOnlyTool("jenkins_get_flaky_test_stats", "Get Flaky Test Stats", "Analyze compact JUnit test status histories across selected builds for one job. Supports a recent build-summary window, explicit build numbers, build number ranges, result filtering, minTransitions, bounded parallelism, and a returned-test limit applied after sorting by transition count. Running builds and builds with no JUnit report are ignored, missing per-test observations do not count as transitions, and failedBuilds are references only for targeted jenkins_get_test_report follow-up."), func(ctx context.Context, in jenkinstools.FlakyTestStatsRequest) (jenkinstools.FlakyTestStatsResponse, error) {
		return jenkinstools.FlakyTestStats(ctx, s.deps, in)
	})
	addConfiguredTool(s, readOnlyTool("jenkins_list_lockable_resources", "List Lockable Resources", "List Lockable Resources plugin state with name, label, and state filters, pagination, and label counts. Use for controller-wide availability and holder inspection."), func(ctx context.Context, in jenkinstools.ListLockableResourcesRequest) (jenkinstools.ListLockableResourcesResponse, error) {
		return jenkinstools.ListLockableResources(ctx, s.deps, in)
	})
	addConfiguredTool(s, readOnlyTool("jenkins_get_build_lockable_resources", "Get Build Lockable Resources", "Inspect lock step requests from the exported Pipeline flow graph and wfapi details for one build without listing controller resources. Returns raw arguments and visibility warnings; current ownership is unavailable."), func(ctx context.Context, in jenkinstools.BuildRequest) (jenkinstools.BuildLockableResourcesResponse, error) {
		return jenkinstools.BuildLockableResources(ctx, s.deps, in)
	})
	addConfiguredTool(s, readOnlyTool("jenkins_get_pipeline_run", "Get Pipeline Run", "Fetch Pipeline stage evidence and pending input-step actions using the Jenkins Pipeline REST wfapi endpoint when available."), func(ctx context.Context, in jenkinstools.BuildRequest) (jenkinstools.PipelineRunResponse, error) {
		return jenkinstools.PipelineRun(ctx, s.deps, in)
	})
	addConfiguredTool(s, readOnlyTool("jenkins_get_pipeline_graph", "Get Pipeline Graph", "Page native Pipeline graph nodes, including parallel branch and block boundaries, with targeted wfapi timings. Requires a completed build. Follow nextStart with the same controller, job, and build until hasMore=false. Missing wfapi metadata preserves native nodes and pagination with per-node warnings. Node durations can overlap; inspect timingComplete before timing analysis."), func(ctx context.Context, in jenkinstools.PipelineGraphRequest) (jenkinstools.PipelineGraphResponse, error) {
		return jenkinstools.PipelineGraph(ctx, s.deps, in)
	})
	addConfiguredTool(s, readOnlyTool("jenkins_get_pipeline_stage", "Get Pipeline Stage", "Fetch Pipeline stage details and upstream child nodes with unknown graph completeness. For a complete inventory on completed builds, use jenkins_get_pipeline_graph."), func(ctx context.Context, in jenkinstools.PipelineStageRequest) (jenkinstools.PipelineStageResponse, error) {
		return jenkinstools.PipelineStage(ctx, s.deps, in)
	})
	addConfiguredTool(s, readOnlyTool("jenkins_get_pipeline_node_log", "Get Pipeline Node Log", "Fetch bounded log output for the requested Pipeline flow node id; missing wfapi metadata leaves status unknown with warnings. Prefer this over jenkins_get_log for Pipeline builds to reduce noise and context size."), func(ctx context.Context, in jenkinstools.PipelineNodeLogRequest) (jenkinstools.PipelineNodeLogResponse, error) {
		return jenkinstools.PipelineNodeLog(ctx, s.deps, in)
	})
	addConfiguredTool(s, readOnlyTool("jenkins_get_replay_scripts", "Get Replay Scripts", "Fetch Jenkins Pipeline Replay scripts through the optional MCP plugin (requires Item.EXTENDED_READ), with native HTML fallback when the plugin/tool is absent or controller mcpPluginMode is off. Includes primary and loaded-script identifiers, content, size, truncation state, and full-content digests. Script access does not establish replay permission."), func(ctx context.Context, in jenkinstools.ReplayScriptsRequest) (jenkinstools.ReplayScriptsResponse, error) {
		return jenkinstools.ReplayScripts(ctx, s.deps, in)
	})
	addConfiguredTool(s, additiveMutationTool("jenkins_download_artifact", "Download Artifact", "Stream a Jenkins artifact to the configured safe server-local artifact directory, bounded by artifacts.maxDownloadBytes (default 256 MiB). When a client artifact directory is configured, the response also includes a translated clientPath for the MCP client host. This does not change Jenkins state and is not gated by mutations.enabled."), func(ctx context.Context, in jenkinstools.DownloadArtifactRequest) (jenkinstools.DownloadArtifactResponse, error) {
		return jenkinstools.DownloadArtifact(ctx, s.deps, in)
	})
	addConfiguredTool(s, readOnlyTool("jenkins_list_artifacts", "List Artifacts", "List artifacts for a Jenkins build without fetching artifact content."), func(ctx context.Context, in jenkinstools.BuildRequest) (jenkinstools.ListArtifactsResponse, error) {
		return jenkinstools.ListArtifacts(ctx, s.deps, in)
	})
	addConfiguredTool(s, readOnlyTool("jenkins_read_artifact", "Read Artifact", "Read a small text Jenkins artifact inline, bounded by configured inline response limits."), func(ctx context.Context, in jenkinstools.ReadArtifactRequest) (jenkinstools.ReadArtifactResponse, error) {
		return jenkinstools.ReadArtifact(ctx, s.deps, in)
	})
	addConfiguredTool(s, readOnlyTool("jenkins_list_issues", "List Issues", "List paged Warnings NG issues for a Jenkins build, with typed tool discovery and issue fields."), func(ctx context.Context, in jenkinstools.ListIssuesRequest) (jenkinstools.ListIssuesResponse, error) {
		return jenkinstools.ListIssues(ctx, s.deps, in)
	})
	addConfiguredTool(s, readOnlyTool("jenkins_get_changes", "Get Changes", "Fetch SCM change sets for a Jenkins build."), func(ctx context.Context, in jenkinstools.BuildRequest) (jenkinstools.ChangesResponse, error) {
		return jenkinstools.Changes(ctx, s.deps, in)
	})
	addConfiguredTool(s, readOnlyTool("jenkins_watch_build", "Watch Build", "Bootstrap or long-poll a Jenkins build watcher. The first call without lastState returns immediately with a short server-held watch.state ID; pass that state back as lastState on later calls to wait until completion or required Pipeline input (default waitFor=completion_or_input); use waitFor=change to also wake on Pipeline stage-status or pending input changes. Timeout responses omit build and pipeline snapshots; continue with the returned ID. Invalid or expired lastState values return an error and must be re-bootstrapped. Prefer this over jenkins_get_build when waiting for progress."), func(ctx context.Context, in jenkinstools.WatchBuildRequest) (jenkinstools.WatchBuildResponse, error) {
		return jenkinstools.WatchBuild(ctx, s.deps, in)
	})
	addConfiguredTool(s, readOnlyTool("jenkins_get_pipeline_inputs", "Get Pipeline Inputs", "Inspect pending native Pipeline input steps and parameter definitions without returning defaults."), func(ctx context.Context, in jenkinstools.BuildRequest) (jenkinstools.PipelineInputsResponse, error) {
		return jenkinstools.PipelineInputs(ctx, s.deps, in)
	})
	addConfiguredTool(s, additiveMutationTool("jenkins_proceed_pipeline_input", "Proceed Pipeline Input", "Approve a selected pending Pipeline input with all required parameter values. Jenkins enforces submitter permissions. Acceptance does not imply build completion. Do not retry an uncertain response automatically. Disabled unless mutations.enabled is true."), func(ctx context.Context, in jenkinstools.ProceedPipelineInputRequest) (model.PipelineInputResult, error) {
		return jenkinstools.ProceedPipelineInput(ctx, s.deps, in)
	})
	addConfiguredTool(s, destructiveMutationTool("jenkins_abort_pipeline_input", "Abort Pipeline Input", "Reject a selected pending Pipeline input; this can abort the Pipeline unless handled by its script. Do not retry an uncertain response automatically. Disabled unless mutations.enabled is true."), func(ctx context.Context, in jenkinstools.PipelineInputRequest) (model.PipelineInputResult, error) {
		return jenkinstools.AbortPipelineInput(ctx, s.deps, in)
	})
	addConfiguredTool(s, additiveMutationTool("jenkins_poll_scm", "Poll SCM", "Request SCM polling for a Jenkins job. Jenkins decides whether source changes warrant a build. Acceptance does not confirm polling ran; disabled jobs or jobs without a Poll SCM trigger may do nothing. Disabled unless mutations.enabled is true."), func(ctx context.Context, in jenkinstools.PollSCMRequest) (jenkinstools.PollSCMResponse, error) {
		return jenkinstools.PollSCM(ctx, s.deps, in)
	})
	addConfiguredTool(s, additiveMutationTool("jenkins_trigger_build", "Trigger Build", "Trigger a Jenkins build. First call jenkins_get_job to discover available build parameter definitions (names, types, descriptions, defaults, choices, and required flags), then supply selected values via the parameters map. Disabled unless mutations.enabled is true."), func(ctx context.Context, in jenkinstools.TriggerBuildRequest) (jenkinstools.TriggerBuildResponse, error) {
		return jenkinstools.TriggerBuild(ctx, s.deps, in)
	})
	addConfiguredTool(s, additiveMutationTool("jenkins_replay_build", "Replay Build", "Replay a Jenkins Pipeline build, preferring the Jenkins MCP plugin for an authoritative queueId to resolve with queue tools. Native fallback reports a predicted scheduledBuild. Supports full primary and loaded-script overrides. Scheduling errors never fall back or retry; inspect Jenkins before retrying an uncertain outcome. Disabled unless mutations.enabled is true."), func(ctx context.Context, in jenkinstools.ReplayBuildRequest) (jenkinstools.ReplayBuildResponse, error) {
		return jenkinstools.ReplayBuild(ctx, s.deps, in)
	})
	addConfiguredTool(s, readOnlyTool("jenkins_get_queue_item", "Get Queue Item", "Inspect a Jenkins queue item by id."), func(ctx context.Context, in jenkinstools.QueueItemRequest) (jenkinstools.QueueItemResponse, error) {
		return jenkinstools.QueueItem(ctx, s.deps, in)
	})
	addConfiguredTool(s, readOnlyTool("jenkins_watch_queue_item", "Watch Queue Item", "Bootstrap or long-poll a Jenkins queue item watcher. The first call without lastState returns immediately with a short server-held watch.state ID; pass that state back as lastState on later calls to wait until stable queue item fields change, the item receives an executable build, is cancelled, disappears from the queue, or reaches waitTimeoutMs. Jenkins why text changes, such as quiet-period countdowns, do not wake the long poll by themselves. Timeout responses omit item and build snapshots; continue with the returned ID."), func(ctx context.Context, in jenkinstools.WatchQueueItemRequest) (jenkinstools.WatchQueueItemResponse, error) {
		return jenkinstools.WatchQueueItem(ctx, s.deps, in)
	})
	addConfiguredTool(s, readOnlyTool("jenkins_list_nodes", "List Nodes", "Inspect Jenkins computers and executor placement, including offline state, assigned labels, regular and one-off executors, resolved running build references, and optional known monitor measurements. This is computer state; configured zero-executor nodes may be absent."), func(ctx context.Context, in jenkinstools.BaseRequest) (jenkinstools.ListNodesResponse, error) {
		return jenkinstools.ListNodes(ctx, s.deps, in)
	})
	addConfiguredTool(s, readOnlyTool("jenkins_list_queue", "List Queue", "List current Jenkins queue items."), func(ctx context.Context, in jenkinstools.BaseRequest) (jenkinstools.ListQueueResponse, error) {
		return jenkinstools.ListQueue(ctx, s.deps, in)
	})
	addConfiguredTool(s, idempotentDestructiveMutationTool("jenkins_cancel_queue_item", "Cancel Queue Item", "Cancel a queued Jenkins item. Disabled unless mutations.enabled is true."), func(ctx context.Context, in jenkinstools.QueueItemRequest) (jenkinstools.CancelQueueItemResponse, error) {
		return jenkinstools.CancelQueueItem(ctx, s.deps, in)
	})
	addConfiguredTool(s, idempotentDestructiveMutationTool("jenkins_cancel_build", "Cancel Build", "Cancel a running Jenkins build. Disabled unless mutations.enabled is true."), func(ctx context.Context, in jenkinstools.BuildRequest) (jenkinstools.CancelBuildResponse, error) {
		return jenkinstools.CancelBuild(ctx, s.deps, in)
	})
}
