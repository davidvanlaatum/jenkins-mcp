package api

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"

	apperrors "github.com/david/jenkins-mcp/internal/errors"
	"github.com/david/jenkins-mcp/internal/jenkins/model"
	"github.com/david/jenkins-mcp/internal/jenkins/urlx"
)

// PipelineGraph pages the native inventory before fetching individual node timings.
// Completed builds keep offsets stable across requests; live graphs can reorder at joins.
func (a *API) PipelineGraph(ctx context.Context, job string, build, start, limit int) (model.PipelineGraphPage, error) {
	if start < 0 || limit < 1 || limit > 100 || start > 2147483647-limit-1 {
		return model.PipelineGraphPage{}, apperrors.Wrap(apperrors.CodeInvalidRequest, "invalid Pipeline graph page", nil)
	}
	path := urlx.JobPath(job) + "/" + strconv.Itoa(build)
	tree := fmt.Sprintf("building,result,actions[_class,nodes[id,displayName,parents]{%d,%d}]", start, start+limit+1)
	var raw struct {
		Building *bool  `json:"building"`
		Result   string `json:"result"`
		Actions  []struct {
			Class string `json:"_class"`
			Nodes []struct {
				ID      string   `json:"id"`
				Name    string   `json:"displayName"`
				Class   string   `json:"_class"`
				Parents []string `json:"parents"`
			} `json:"nodes"`
		} `json:"actions"`
	}
	if err := a.client.GetJSON(ctx, path+"/api/json", url.Values{"tree": {tree}}, &raw); err != nil {
		return model.PipelineGraphPage{}, err
	}
	if raw.Building == nil || *raw.Building || raw.Result == "" {
		return model.PipelineGraphPage{}, apperrors.Wrap(apperrors.CodeUnsupported, "Pipeline graph pagination requires a completed build; retry after completion", nil)
	}
	page := model.PipelineGraphPage{Nodes: []model.PipelineGraphNode{}, Source: "FlowGraphAction+wfapi", Completeness: "unknown", Start: start, Limit: limit, TimingComplete: true}
	for _, action := range raw.Actions {
		if action.Class != flowGraphActionClass {
			continue
		}
		if action.Nodes == nil {
			break
		}
		if len(action.Nodes) > limit+1 {
			return model.PipelineGraphPage{}, apperrors.Wrap(apperrors.CodeUnsupported, "Jenkins did not honor the native graph page bound", nil)
		}
		page.HasMore = len(action.Nodes) > limit
		nodes := action.Nodes[:min(len(action.Nodes), limit)]
		page.Completeness = "complete"
		if start > 0 || page.HasMore {
			page.Completeness = "incomplete"
			page.Warnings = append(page.Warnings, "This response is one page of the build graph. Collect pages from start=0 through hasMore=false for the complete inventory; parent ids may refer to other pages.")
		}
		if page.HasMore {
			next := start + len(nodes)
			page.NextStart = &next
		}
		if len(nodes) == 0 {
			page.Completeness = "unknown"
			page.TimingComplete = false
			page.Warnings = append(page.Warnings, "No graph nodes were exported at this offset; this does not prove that execution metadata is available or that the build graph is empty.")
		}
		for _, node := range nodes {
			if node.ID == "" || node.Class == "" || node.Parents == nil {
				return model.PipelineGraphPage{}, apperrors.Wrap(apperrors.CodeUnsupported, "Jenkins omitted required native graph node metadata", nil)
			}
			var timing struct {
				ID       string               `json:"id"`
				Status   model.PipelineStatus `json:"status"`
				Start    *int64               `json:"startTimeMillis"`
				Duration *int64               `json:"durationMillis"`
				Pause    *int64               `json:"pauseDurationMillis"`
			}
			endpoint := path + "/execution/node/" + url.PathEscape(node.ID) + "/wfapi/describe"
			if err := a.client.GetJSON(ctx, endpoint, nil, &timing); err != nil {
				var domain *apperrors.Error
				if errors.As(err, &domain) && domain.Code == apperrors.CodeNotFound {
					return model.PipelineGraphPage{}, apperrors.Wrap(apperrors.CodeUnsupported, "Jenkins wfapi node timing is unavailable; complete graph timing cannot be retrieved through this backend", map[string]any{"nodeId": node.ID, "endpoint": endpoint})
				}
				return model.PipelineGraphPage{}, err
			}
			if timing.ID != "" && timing.ID != node.ID {
				return model.PipelineGraphPage{}, apperrors.Wrap(apperrors.CodeJenkins, "Jenkins returned mismatched graph node timing", map[string]any{"nodeId": node.ID})
			}
			graphNode := model.PipelineGraphNode{ID: node.ID, Name: node.Name, Class: node.Class, ParentNodes: node.Parents}
			if timing.ID == "" {
				graphNode.Warnings = []string{fmt.Sprintf("Node %s: wfapi returned no identity; timing and status metadata are unavailable. Native graph identity and parent edges are preserved.", node.ID)}
			} else {
				graphNode.Status = timing.Status
				graphNode.StartTime = timing.Start
				graphNode.DurationMS = timing.Duration
				graphNode.PauseMS = timing.Pause
				if timing.Start == nil || *timing.Start <= 0 || timing.Duration == nil || *timing.Duration < 0 {
					graphNode.Warnings = []string{fmt.Sprintf("Node %s: wfapi start time or duration is unavailable or invalid; exact timing conclusions require additional evidence.", node.ID)}
				}
			}
			if len(graphNode.Warnings) > 0 {
				page.TimingComplete = false
			}
			page.Nodes = append(page.Nodes, graphNode)
		}
		if !page.TimingComplete {
			page.Warnings = append(page.Warnings, "Some node timestamps or durations are unavailable; do not infer exact branch completion or critical-path timing from missing values.")
		}
		return page, nil
	}
	return model.PipelineGraphPage{}, apperrors.Wrap(apperrors.CodeUnsupported, "Jenkins did not export FlowGraphAction nodes; complete graph retrieval is unavailable through this backend", nil)
}
