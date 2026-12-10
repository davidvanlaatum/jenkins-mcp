package jenkins

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/david/jenkins-mcp/internal/config"
	apperrors "github.com/david/jenkins-mcp/internal/errors"
	jenkinsapi "github.com/david/jenkins-mcp/internal/jenkins/api"
	jenkinsclient "github.com/david/jenkins-mcp/internal/jenkins/client"
	"github.com/davidvanlaatum/dvgoutils/logging/testhandler"
	"github.com/stretchr/testify/require"
)

func TestPipelineResponseLimits(t *testing.T) {
	ctx, _, _ := testhandler.SetupTestHandler(t)
	r := require.New(t)
	var tree string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/job/app/7/api/json":
			tree = req.URL.Query().Get("tree")
			_, _ = fmt.Fprint(w, `{"building":false,"result":"SUCCESS","actions":[{"_class":"org.jenkinsci.plugins.workflow.job.views.FlowGraphAction","nodes":[{"_class":"FlowStartNode","id":"2","parents":[]}]}]}`)
		case "/job/app/7/execution/node/2/wfapi/describe":
			_, _ = fmt.Fprint(w, `{"id":"2","startTimeMillis":1234,"durationMillis":0}`)
		case "/job/app/7/execution/node/5/wfapi/describe":
			_, _ = fmt.Fprint(w, `{"id":"5","stageFlowNodes":[{"id":"2"}]}`)
		default:
			http.NotFound(w, req)
		}
	}))
	defer server.Close()
	cfg := config.Defaults()
	cfg.DefaultController = "test"
	cfg.Controllers = []config.ControllerConfig{{ID: "test", URL: server.URL}}
	client, err := jenkinsclient.New(ctx, cfg.Controllers[0])
	r.NoError(err)
	deps := Deps{Config: cfg, Jenkins: map[string]*jenkinsapi.API{"test": jenkinsapi.New("test", client)}}
	request := PipelineGraphRequest{BuildRequest: BuildRequest{Job: "app", Build: 7}}
	got, err := PipelineGraph(ctx, deps, request)
	r.NoError(err)
	r.Equal(50, got.Graph.Limit)
	r.Equal("building,result,actions[_class,nodes[id,displayName,parents]{0,51}]", tree)
	request.Limit = 1000
	got, err = PipelineGraph(ctx, deps, request)
	r.NoError(err)
	r.Equal(100, got.Graph.Limit)
	deps.Config.Limits.MaxResponseBytes = 10
	got, err = PipelineGraph(ctx, deps, request)
	var domain *apperrors.Error
	r.ErrorAs(err, &domain)
	r.Equal(apperrors.CodeJenkins, domain.Code)
	r.Equal("mcp_response_bytes", domain.Detail.(map[string]any)["source"])
	r.Empty(got.Graph.Nodes, "byte-limit failure must not return an apparently complete partial graph")
	stage, err := PipelineStage(ctx, deps, PipelineStageRequest{Job: "app", Build: 7, StageID: "5"})
	r.ErrorAs(err, &domain)
	r.Empty(stage.Stage.Nodes)
	deps.Config.Limits.MaxResponseBytes = 0
	_, err = PipelineGraph(ctx, deps, request)
	r.NoError(err, "unset limits use the configured defaults")
	request.Start = -1
	_, err = PipelineGraph(ctx, deps, request)
	r.Error(err)
	request.Build = 0
	_, err = PipelineGraph(ctx, deps, request)
	r.Error(err)
	request.Build = 7
	request.Controller = "missing"
	_, err = PipelineGraph(ctx, deps, request)
	r.Error(err)
}
