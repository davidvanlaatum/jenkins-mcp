package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/david/jenkins-mcp/internal/jenkins/model"

	"github.com/davidvanlaatum/dvgoutils/logging/testhandler"
	"github.com/stretchr/testify/require"
)

func TestPipelineNodeLogWithoutMetadataIdentity(t *testing.T) {
	for _, cached := range []bool{false, true} {
		for _, body := range []string{`null`, `{}`, `{"status":"SUCCESS"}`} {
			t.Run(fmt.Sprintf("cached=%v/%s", cached, body), func(t *testing.T) {
				ctx, _, _ := testhandler.SetupTestHandler(t)
				r := require.New(t)
				const log = "timestamped workspace setup output\n"
				handler := func(w http.ResponseWriter, req *http.Request) {
					if strings.HasSuffix(req.URL.Path, "/wfapi/describe") {
						_, _ = fmt.Fprint(w, body)
						return
					}
					r.Equal("/job/app/7/execution/node/212/log/logText/progressiveText", req.URL.Path)
					start, err := strconv.Atoi(req.URL.Query().Get("start"))
					r.NoError(err)
					w.Header().Set("X-Text-Size", strconv.Itoa(len(log)))
					_, _ = fmt.Fprint(w, log[start:])
				}
				factory := newTestAPI
				if cached {
					factory = newTestAPIWithLogCache
				}
				api := factory(t, handler)
				for range 2 {
					got, err := api.PipelineNodeLog(ctx, "app", 7, "212", 1024)
					r.NoError(err)
					r.Equal("212", got.NodeID)
					r.Empty(got.NodeStatus)
					r.Equal(log, got.Text)
					r.Equal(int64(len(log)), got.Length)
					r.False(got.Truncated)
					encoded, err := json.Marshal(got)
					r.NoError(err)
					var response map[string]any
					r.NoError(json.Unmarshal(encoded, &response))
					r.NotEmpty(response["warnings"])
				}
			})
		}
	}
}

func TestPipelineNodeLogMetadataErrorsRemainErrors(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"mismatched identity", `{"id":"other","status":"SUCCESS"}`, 200},
		{"invalid JSON", `{`, 200},
		{"wrong JSON type", `[]`, 200},
		{"authorization denied", "", 403},
		{"absent endpoint", "", 404},
		{"server failure", "", 500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, _, _ := testhandler.SetupTestHandler(t)
			r := require.New(t)
			calls := 0
			api := newTestAPI(t, func(w http.ResponseWriter, req *http.Request) {
				calls++
				r.True(strings.HasSuffix(req.URL.Path, "/wfapi/describe"), "metadata errors must stop before log retrieval")
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprint(w, tc.body)
			})
			got, err := api.PipelineNodeLog(ctx, "app", 7, "212", 1024)
			r.Error(err)
			r.Empty(got.NodeID)
			r.Equal(1, calls)
		})
	}
}

func TestPipelineNodeLogRefreshesMissingIdentity(t *testing.T) {
	ctx, _, _ := testhandler.SetupTestHandler(t)
	r := require.New(t)
	var available atomic.Bool
	api := newTestAPIWithLogCache(t, func(w http.ResponseWriter, req *http.Request) {
		if strings.HasSuffix(req.URL.Path, "/wfapi/describe") {
			if available.Load() {
				_, _ = fmt.Fprint(w, `{"id":"212","status":"SUCCESS"}`)
			} else {
				_, _ = fmt.Fprint(w, `{"status":"SUCCESS"}`)
			}
			return
		}
		w.Header().Set("X-Text-Size", "3")
		_, _ = fmt.Fprint(w, "log")
	})
	first, err := api.PipelineNodeLog(ctx, "app", 7, "212", 1024)
	r.NoError(err)
	r.Equal("212", first.NodeID)
	r.Empty(first.NodeStatus)
	r.NotEmpty(first.Warnings)
	available.Store(true)
	r.Eventually(func() bool {
		refreshed, err := api.PipelineNodeLog(ctx, "app", 7, "212", 1024)
		return err == nil && refreshed.NodeID == "212" && refreshed.NodeStatus == model.PipelineStatusSuccess && len(refreshed.Warnings) == 0
	}, 5*time.Second, 50*time.Millisecond, "ID-less metadata must refresh rather than being cached as terminal success")
}
