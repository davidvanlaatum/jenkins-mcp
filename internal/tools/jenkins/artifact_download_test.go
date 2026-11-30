package jenkins

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/davidvanlaatum/dvgoutils/logging/testhandler"
	"github.com/stretchr/testify/require"
)

func TestDownloadArtifactLargerThanResponseLimit(t *testing.T) {
	r := require.New(t)
	ctx, _, _ := testhandler.SetupTestHandler(t)
	content := bytes.Repeat([]byte("artifact"), 2*1024*1024)
	deps := newJenkinsTestDeps(t, func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/job/app/43/artifact/report.bin" {
			t.Errorf("unexpected artifact path: %s", req.URL.Path)
			http.NotFound(w, req)
			return
		}
		_, _ = io.Copy(w, bytes.NewReader(content))
	})
	deps.Config.Artifacts.DownloadDir = t.TempDir()
	got, err := DownloadArtifact(ctx, deps, DownloadArtifactRequest{Job: "app", Build: 43, RelativePath: "report.bin"})
	r.NoError(err)
	r.Equal(len(content), got.Download.Bytes)
	data, err := os.ReadFile(got.Download.Path)
	r.NoError(err)
	r.Equal(content, data)
}

func TestDownloadArtifactFailurePreservesDestination(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     int
		content    string
		chunked    bool
		incomplete bool
	}{
		{"oversize", http.StatusOK, "too large", false, false},
		{"chunked oversize", http.StatusOK, "too large", true, false},
		{"interrupted", http.StatusOK, "ab", false, true},
		{"http error", http.StatusNotFound, "missing", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := require.New(t)
			ctx, _, _ := testhandler.SetupTestHandler(t)
			deps := newJenkinsTestDeps(t, func(w http.ResponseWriter, req *http.Request) {
				if tc.incomplete {
					w.Header().Set("Content-Length", "4")
				}
				w.WriteHeader(tc.status)
				if tc.chunked {
					w.(http.Flusher).Flush()
				}
				_, _ = io.WriteString(w, tc.content)
			})
			deps.Config.Artifacts.DownloadDir = t.TempDir()
			deps.Config.Artifacts.MaxDownloadBytes = 4
			dest := filepath.Join(deps.Config.Artifacts.DownloadDir, "app", "report.bin")
			r.NoError(os.MkdirAll(filepath.Dir(dest), 0700))
			r.NoError(os.WriteFile(dest, []byte("original"), 0600))
			_, err := DownloadArtifact(ctx, deps, DownloadArtifactRequest{Job: "app", Build: 43, RelativePath: "report.bin"})
			r.Error(err)
			data, err := os.ReadFile(dest)
			r.NoError(err)
			r.Equal("original", string(data))
			entries, err := os.ReadDir(filepath.Dir(dest))
			r.NoError(err)
			r.Len(entries, 1, "failed download must remove its temporary file")
		})
	}
}
