package jenkins

import (
	"context"
	"encoding/json"

	"github.com/david/jenkins-mcp/internal/config"
	apperrors "github.com/david/jenkins-mcp/internal/errors"
	"github.com/david/jenkins-mcp/internal/jenkins/model"
	"github.com/david/jenkins-mcp/internal/pagination"
)

type PipelineGraphRequest struct {
	BuildRequest
	Start int `json:"start,omitempty" jsonschema:"Zero-based native graph offset; start at 0 and follow nextStart with the same controller, job, and completed build"`
	Limit int `json:"limit,omitempty" jsonschema:"Maximum graph nodes and node timing requests per page; defaults to 50 and is capped at 100; reduce if the response exceeds byte limits"`
}
type PipelineGraphResponse struct {
	Graph model.PipelineGraphPage `json:"graph" jsonschema:"Page of native build graph nodes and targeted wfapi timings; requires a completed build"`
}

func PipelineGraph(ctx context.Context, deps Deps, in PipelineGraphRequest) (PipelineGraphResponse, error) {
	if err := validateBuild(in.Job, in.Build); err != nil {
		return PipelineGraphResponse{}, err
	}
	api, err := apiFor(deps, in.Controller)
	if err != nil {
		return PipelineGraphResponse{}, err
	}
	graph, err := api.PipelineGraph(ctx, in.Job, in.Build, in.Start, pagination.BoundLimit(in.Limit, 50, 100))
	if err != nil {
		return PipelineGraphResponse{}, err
	}
	response := PipelineGraphResponse{Graph: graph}
	if err := checkPipelineResponseSize(deps, response); err != nil {
		return PipelineGraphResponse{}, err
	}
	return response, nil
}

func checkPipelineResponseSize(deps Deps, response any) error {
	encoded, err := json.Marshal(response)
	if err != nil {
		return apperrors.Wrap(apperrors.CodeJenkins, "cannot encode Pipeline response", err.Error())
	}
	maxBytes := deps.Config.Limits.MaxResponseBytes
	if maxBytes <= 0 {
		maxBytes = config.Defaults().Limits.MaxResponseBytes
	}
	if int64(len(encoded)) > maxBytes {
		return apperrors.Wrap(apperrors.CodeJenkins, "Pipeline response exceeds configured MCP byte limit; use jenkins_get_pipeline_graph with a smaller limit", map[string]any{"source": "mcp_response_bytes", "maxBytes": maxBytes, "bytes": len(encoded)})
	}
	return nil
}
