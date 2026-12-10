//go:build !no_integration

package mcpserver

import (
	"net/url"
	"strconv"
	"strings"
	"testing"

	jenkinsclient "github.com/david/jenkins-mcp/internal/jenkins/client"
	"github.com/david/jenkins-mcp/internal/jenkins/model"
	"github.com/david/jenkins-mcp/internal/testutil/jenkinscontainer"
	jenkinstools "github.com/david/jenkins-mcp/internal/tools/jenkins"
	"github.com/davidvanlaatum/dvgoutils/logging/testhandler"
	"github.com/stretchr/testify/require"
)

func TestIntegrationPipelineGraph(t *testing.T) {
	ctx, _, _ := testhandler.SetupTestHandler(t)
	r := require.New(t)
	fixture := jenkinscontainer.Start(t)
	cfg, api := fixture.Controller(t, "read-only")
	_, admin := fixture.Controller(t, "admin")
	_, err := admin.TriggerBuild(ctx, "example-large-graph", nil)
	r.NoError(err)
	build := jenkinscontainer.WaitForBuildResult(t, api, "example-large-graph", model.BuildResultSuccess)
	client, err := jenkinsclient.New(ctx, cfg.Controllers[0])
	r.NoError(err)
	// Independently compare all paged nodes and parent edges against the full native inventory.
	var native struct {
		Actions []struct {
			Class string `json:"_class"`
			Nodes []struct {
				ID      string   `json:"id"`
				Parents []string `json:"parents"`
			} `json:"nodes"`
		} `json:"actions"`
	}
	r.NoError(client.GetJSON(ctx, "/job/example-large-graph/"+strconv.Itoa(build)+"/api/json", url.Values{"tree": {"actions[_class,nodes[id,parents]]"}}, &native))
	expected := map[string][]string{}
	for _, action := range native.Actions {
		if action.Class == "org.jenkinsci.plugins.workflow.job.views.FlowGraphAction" {
			for _, node := range action.Nodes {
				expected[node.ID] = node.Parents
			}
		}
	}
	r.Greater(len(expected), 240)
	session, cleanup := connectIntegrationMCP(t, fixture, "read-only")
	defer cleanup()
	seen := map[string][]string{}
	joins, branches := 0, 0
	missingTimingNodeID := ""
	start := 0
	for {
		page := callIntegrationTool[jenkinstools.PipelineGraphResponse](t, session, "jenkins_get_pipeline_graph", map[string]any{"job": "example-large-graph", "build": build, "start": start, "limit": 100}).Graph
		r.Equal("incomplete", page.Completeness)
		r.NotEmpty(page.Nodes)
		for _, node := range page.Nodes {
			_, duplicate := seen[node.ID]
			r.False(duplicate, "duplicate node %s", node.ID)
			seen[node.ID] = node.ParentNodes

			if node.Name == "workspace setup" {
				missingTimingNodeID = node.ID
				r.False(page.TimingComplete)
				r.NotEmpty(node.Warnings)
				r.Empty(node.Status)
				r.Nil(node.StartTime)
				r.Nil(node.DurationMS)
			}
			if len(node.ParentNodes) > 1 {
				joins++
			}
			if strings.Contains(node.Name, "Branch:") {
				r.NotNil(node.StartTime, "branch start timestamp")
				r.Positive(*node.StartTime, "branch start timestamp")
				branches++
			}
		}
		if !page.HasMore {
			r.Nil(page.NextStart)
			break
		}
		r.NotNil(page.NextStart)
		r.Greater(*page.NextStart, start)
		start = *page.NextStart
	}
	r.Equal(expected, seen)

	r.NotEmpty(missingTimingNodeID, "labeled shell step should have native identity despite missing wfapi metadata")
	status, body, _, err := client.GetText(ctx, "/job/example-large-graph/"+strconv.Itoa(build)+"/execution/node/"+missingTimingNodeID+"/wfapi/describe", nil)
	r.NoError(err)
	r.Equal(200, status)
	r.Equal("null", strings.TrimSpace(string(body)), "labeled shell reproduces Jenkins wfapi null metadata")
	nodeLog := callIntegrationTool[jenkinstools.PipelineNodeLogResponse](t, session, "jenkins_get_pipeline_node_log", map[string]any{"job": "example-large-graph", "build": build, "nodeId": missingTimingNodeID}).Log
	r.Equal(missingTimingNodeID, nodeLog.NodeID)
	r.Contains(nodeLog.Text, "graph metadata gap")
	r.Empty(nodeLog.NodeStatus)
	r.NotEmpty(nodeLog.Warnings)
	r.Positive(joins, "parallel join parents must survive pagination")
	r.GreaterOrEqual(branches, 2, "native inventory must include parallel branch boundaries")
	run, err := api.PipelineRun(ctx, "example-large-graph", build)
	r.NoError(err)
	r.NotEmpty(run.Stages)
	stage, err := api.PipelineStage(ctx, "example-large-graph", build, run.Stages[0].ID)
	r.NoError(err)
	r.Equal("unknown", stage.Completeness)
	r.Less(len(stage.Nodes), len(seen), "stage child response must not stand in for the full native inventory")
	// A small graph can be returned as a complete response.
	smallBuild := jenkinscontainer.WaitForBuildResult(t, api, "example-pipeline", model.BuildResultSuccess)
	small := callIntegrationTool[jenkinstools.PipelineGraphResponse](t, session, "jenkins_get_pipeline_graph", map[string]any{"job": "example-pipeline", "build": smallBuild, "limit": 100}).Graph
	r.Equal("complete", small.Completeness)
	r.False(small.HasMore)
	r.NotEmpty(small.Nodes)
	for _, node := range small.Nodes {
		// Verify targeted timing values are copied exactly, including zero durations.
		var timing struct {
			Start    *int64 `json:"startTimeMillis"`
			Duration *int64 `json:"durationMillis"`
		}
		r.NoError(client.GetJSON(ctx, "/job/example-pipeline/"+strconv.Itoa(smallBuild)+"/execution/node/"+node.ID+"/wfapi/describe", nil, &timing))
		r.Equal(timing.Start, node.StartTime)
		r.Equal(timing.Duration, node.DurationMS)
	}
}
