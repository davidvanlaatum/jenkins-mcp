package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	apperrors "github.com/david/jenkins-mcp/internal/errors"

	"github.com/davidvanlaatum/dvgoutils/logging/testhandler"
	"github.com/stretchr/testify/require"
)

func TestPipelineStageCompletenessUnknown(t *testing.T) {
	for _, count := range []int{0, 3, 100, 101, 150} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			ctx, _, _ := testhandler.SetupTestHandler(t)
			r := require.New(t)
			api := newTestAPI(t, func(w http.ResponseWriter, req *http.Request) {
				r.Equal("/job/app/7/execution/node/5/wfapi/describe", req.URL.Path)
				nodes := make([]map[string]any, count)
				for i := range nodes {
					nodes[i] = map[string]any{"id": fmt.Sprint(i + 10)}
				}
				r.NoError(json.NewEncoder(w).Encode(map[string]any{"id": "5", "stageFlowNodes": nodes}))
			})
			got, err := api.PipelineStage(ctx, "app", 7, "5")
			r.NoError(err)
			encoded, err := json.Marshal(got)
			r.NoError(err)
			var response map[string]any
			r.NoError(json.Unmarshal(encoded, &response))
			r.Equal("unknown", response["completeness"])
			r.NotEmpty(response["warnings"])
			r.Len(got.Nodes, count)
		})
	}
}

func TestPipelineGraphPaging(t *testing.T) {
	ctx, _, _ := testhandler.SetupTestHandler(t)
	r := require.New(t)
	var detailIDs []string
	api := newTestAPI(t, func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/job/app/7/api/json" {
			start, end := 0, 0
			_, err := fmt.Sscanf(req.URL.Query().Get("tree"), "building,result,actions[_class,nodes[id,displayName,parents]{%d,%d}]", &start, &end)
			r.NoError(err)
			inventory := []map[string]any{
				{"_class": "FlowStartNode", "id": "2", "parents": []string{}},
				{"_class": "StepStartNode", "id": "4", "parents": []string{"2"}},
				{"_class": "StepEndNode", "id": "8", "parents": []string{"4", "6"}},
			}
			r.NoError(json.NewEncoder(w).Encode(map[string]any{"building": false, "result": "SUCCESS", "actions": []any{map[string]any{"_class": flowGraphActionClass, "nodes": inventory[min(start, 3):min(end, 3)]}}}))
			return
		}
		id := strings.TrimSuffix(strings.TrimPrefix(req.URL.Path, "/job/app/7/execution/node/"), "/wfapi/describe")
		detailIDs = append(detailIDs, id)
		r.NoError(json.NewEncoder(w).Encode(map[string]any{"id": id, "startTimeMillis": 1234, "durationMillis": 0}))
	})
	first, err := api.PipelineGraph(ctx, "app", 7, 0, 2)
	r.NoError(err)
	r.Equal("incomplete", first.Completeness)
	r.True(first.HasMore)
	r.Equal(2, *first.NextStart)
	r.True(first.TimingComplete)
	r.Equal([]string{"2", "4"}, detailIDs, "lookahead node must not trigger a detail request")
	last, err := api.PipelineGraph(ctx, "app", 7, *first.NextStart, 2)
	r.NoError(err)
	r.False(last.HasMore)
	r.Nil(last.NextStart)
	r.Equal("incomplete", last.Completeness, "a final page alone is not the entire graph")
	r.Equal([]string{"4", "6"}, last.Nodes[0].ParentNodes, "preserve native join parents even outside this page")
	whole, err := api.PipelineGraph(ctx, "app", 7, 0, 3)
	r.NoError(err)
	r.Equal("complete", whole.Completeness)
	r.Len(whole.Nodes, 3)
}

func TestPipelineGraphUnavailableAndMalformed(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		code       apperrors.Code
	}{
		{"live", `{"building":true,"result":null}`, apperrors.CodeUnsupported},
		{"unknown build state", `{"actions":[]}`, apperrors.CodeUnsupported},
		{"missing backend", `{"building":false,"result":"SUCCESS","actions":[]}`, apperrors.CodeUnsupported},
		{"missing nodes", `{"building":false,"result":"SUCCESS","actions":[{"_class":"org.jenkinsci.plugins.workflow.job.views.FlowGraphAction"}]}`, apperrors.CodeUnsupported},
		{"missing parents", `{"building":false,"result":"SUCCESS","actions":[{"_class":"org.jenkinsci.plugins.workflow.job.views.FlowGraphAction","nodes":[{"_class":"FlowStartNode","id":"2"}]}]}`, apperrors.CodeUnsupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, _, _ := testhandler.SetupTestHandler(t)
			r := require.New(t)
			calls := 0
			api := newTestAPI(t, func(w http.ResponseWriter, req *http.Request) { calls++; _, _ = fmt.Fprint(w, tc.body) })
			_, err := api.PipelineGraph(ctx, "app", 7, 0, 10)
			var domain *apperrors.Error
			r.ErrorAs(err, &domain)
			r.Equal(tc.code, domain.Code)
			r.Equal(1, calls, "do not probe guessed nodes or fall back to capped stage children")
		})
	}
}

func TestPipelineGraphEmptyAndMissingTiming(t *testing.T) {
	for _, empty := range []bool{true, false} {
		t.Run(fmt.Sprint(empty), func(t *testing.T) {
			ctx, _, _ := testhandler.SetupTestHandler(t)
			r := require.New(t)
			api := newTestAPI(t, func(w http.ResponseWriter, req *http.Request) {
				if strings.HasSuffix(req.URL.Path, "/api/json") {
					nodes := []any{}
					if !empty {
						nodes = append(nodes, map[string]any{"_class": "FlowStartNode", "id": "2", "parents": []string{}})
					}
					r.NoError(json.NewEncoder(w).Encode(map[string]any{"building": false, "result": "SUCCESS", "actions": []any{map[string]any{"_class": flowGraphActionClass, "nodes": nodes}}}))
				} else {
					_, _ = fmt.Fprint(w, `{"id":"2"}`)
				}
			})
			got, err := api.PipelineGraph(ctx, "app", 7, 0, 10)
			r.NoError(err)
			r.False(got.TimingComplete)
			r.NotEmpty(got.Warnings)
			if empty {
				r.Equal("unknown", got.Completeness)
			} else {
				r.Nil(got.Nodes[0].StartTime)
				r.Equal("complete", got.Completeness)
			}
		})
	}
}

func TestPipelineGraphRejectsInvalidPages(t *testing.T) {
	ctx, _, _ := testhandler.SetupTestHandler(t)
	r := require.New(t)
	api := newTestAPI(t, func(w http.ResponseWriter, req *http.Request) { t.Fatal("invalid pages must not contact Jenkins") })
	for _, args := range [][2]int{{-1, 1}, {0, 0}, {0, 101}, {2147483647, 1}} {
		_, err := api.PipelineGraph(ctx, "app", 7, args[0], args[1])
		r.Error(err)
	}
}

func TestPipelineGraphDetailErrorsDoNotFallback(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"mismatched id", `{"id":"other"}`, 200},
		{"malformed result", `{`, 200},
		{"permission denied", "", 403},
		{"absent timing backend", "", 404},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, _, _ := testhandler.SetupTestHandler(t)
			r := require.New(t)
			calls := 0
			api := newTestAPI(t, func(w http.ResponseWriter, req *http.Request) {
				calls++
				if strings.HasSuffix(req.URL.Path, "/api/json") {
					_, _ = fmt.Fprint(w, `{"building":false,"result":"SUCCESS","actions":[{"_class":"org.jenkinsci.plugins.workflow.job.views.FlowGraphAction","nodes":[{"_class":"FlowStartNode","id":"2","parents":[]}]}]}`)
				} else {
					w.WriteHeader(tc.status)
					_, _ = fmt.Fprint(w, tc.body)
				}
			})
			got, err := api.PipelineGraph(ctx, "app", 7, 0, 1)
			r.Error(err)
			r.Empty(got.Nodes)
			r.Equal(2, calls)
		})
	}
}

func TestPipelineGraphContinuesPastMissingTimingIdentity(t *testing.T) {
	for _, body := range []string{`null`, `{}`, `{"status":"SUCCESS","startTimeMillis":1234,"durationMillis":8}`} {
		t.Run(body, func(t *testing.T) {
			ctx, _, _ := testhandler.SetupTestHandler(t)
			r := require.New(t)
			api := newTestAPI(t, func(w http.ResponseWriter, req *http.Request) {
				if strings.HasSuffix(req.URL.Path, "/api/json") {
					start, end := 0, 0
					_, err := fmt.Sscanf(req.URL.Query().Get("tree"), "building,result,actions[_class,nodes[id,displayName,parents]{%d,%d}]", &start, &end)
					r.NoError(err)
					nodes := []map[string]any{{"_class": "StepAtomNode", "id": "212", "displayName": "workspace setup", "parents": []string{"210"}}, {"_class": "StepEndNode", "id": "214", "parents": []string{"212", "211"}}}
					r.NoError(json.NewEncoder(w).Encode(map[string]any{"building": false, "result": "SUCCESS", "actions": []any{map[string]any{"_class": flowGraphActionClass, "nodes": nodes[min(start, 2):min(end, 2)]}}}))
				} else if strings.Contains(req.URL.Path, "/212/") {
					_, _ = fmt.Fprint(w, body)
				} else {
					_, _ = fmt.Fprint(w, `{"id":"214","status":"SUCCESS","startTimeMillis":2345,"durationMillis":0}`)
				}
			})
			first, err := api.PipelineGraph(ctx, "app", 7, 0, 1)
			r.NoError(err)
			r.Len(first.Nodes, 1)
			r.Equal("212", first.Nodes[0].ID)
			r.Equal([]string{"210"}, first.Nodes[0].ParentNodes)
			r.Nil(first.Nodes[0].StartTime)
			r.Nil(first.Nodes[0].DurationMS)
			r.Empty(first.Nodes[0].Status)
			r.False(first.TimingComplete)
			r.True(first.HasMore)
			r.Equal(1, *first.NextStart)
			encoded, err := json.Marshal(first.Nodes[0])
			r.NoError(err)
			var node map[string]any
			r.NoError(json.Unmarshal(encoded, &node))
			r.NotEmpty(node["warnings"])
			last, err := api.PipelineGraph(ctx, "app", 7, *first.NextStart, 1)
			r.NoError(err)
			r.Len(last.Nodes, 1)
			r.Equal("214", last.Nodes[0].ID)
			r.True(last.TimingComplete)
			r.False(last.HasMore)
			whole, err := api.PipelineGraph(ctx, "app", 7, 0, 2)
			r.NoError(err)
			r.Len(whole.Nodes, 2)
			r.Equal("complete", whole.Completeness)
			r.False(whole.TimingComplete)
		})
	}
}
