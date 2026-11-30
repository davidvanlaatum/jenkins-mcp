package artifacts

import (
	"context"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/david/jenkins-mcp/internal/security"
)

type Fetcher interface {
	StreamArtifact(ctx context.Context, job string, number int, relativePath string, dst io.Writer, maxBytes int64) (int64, error)
}
type DownloadResult struct {
	Path       string `json:"path" jsonschema:"Server-local filesystem path where the artifact was written"`
	ClientPath string `json:"clientPath,omitempty" jsonschema:"MCP client-local filesystem path corresponding to path when artifacts.clientDownloadDir is configured"`
	Bytes      int    `json:"bytes" jsonschema:"Number of artifact bytes written"`
}

func Download(ctx context.Context, root, clientRoot string, fetcher Fetcher, job string, number int, relativePath string, maxBytes int64) (DownloadResult, error) {
	cleanArtifactPath, err := security.CleanRelativePath(relativePath)
	if err != nil {
		return DownloadResult{}, err
	}
	relativeDest := path.Join(strings.ReplaceAll(job, `\`, "/"), filepath.ToSlash(cleanArtifactPath))
	dest, err := security.SafeJoin(root, filepath.FromSlash(relativeDest))
	if err != nil {
		return DownloadResult{}, err
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
		return DownloadResult{}, err
	}
	// Publish only a complete download; failures preserve an existing destination.
	file, err := os.CreateTemp(filepath.Dir(dest), ".artifact-*")
	if err != nil {
		return DownloadResult{}, err
	}
	defer func() { _ = file.Close(); _ = os.Remove(file.Name()) }()
	n, err := fetcher.StreamArtifact(ctx, job, number, cleanArtifactPath, file, maxBytes)
	if err != nil {
		return DownloadResult{}, err
	}
	if err := file.Close(); err != nil {
		return DownloadResult{}, err
	}
	if err := os.Rename(file.Name(), dest); err != nil {
		return DownloadResult{}, err
	}
	return DownloadResult{Path: dest, ClientPath: joinClientPath(clientRoot, relativeDest), Bytes: int(n)}, nil
}

func joinClientPath(root, relative string) string {
	if root == "" {
		return ""
	}
	if isWindowsPath(root) {
		windowsRoot := strings.ReplaceAll(root, "/", `\`)
		windowsRelative := strings.ReplaceAll(relative, "/", `\`)
		return strings.TrimRight(windowsRoot, `\`) + `\` + strings.TrimLeft(windowsRelative, `\`)
	}
	return path.Join(root, relative)
}

func isWindowsPath(value string) bool {
	hasDrive := len(value) >= 3 && ((value[0] >= 'A' && value[0] <= 'Z') || (value[0] >= 'a' && value[0] <= 'z')) && value[1] == ':' && (value[2] == '\\' || value[2] == '/')
	return hasDrive || strings.HasPrefix(value, `\\`) || strings.HasPrefix(value, "//")
}
