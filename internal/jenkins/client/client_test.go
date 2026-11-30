package client

import (
	"context"
	stderrors "errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/davidvanlaatum/dvgoutils/logging"
	"github.com/davidvanlaatum/dvgoutils/logging/testhandler"

	"github.com/david/jenkins-mcp/internal/config"
	apperrors "github.com/david/jenkins-mcp/internal/errors"

	"github.com/stretchr/testify/require"
)

func TestReadBoundedReturnsErrorWhenLimitExceeded(t *testing.T) {
	r := require.New(t)

	_, err := readBounded(strings.NewReader("abcdef"), 5)
	r.Error(err, "readBounded() should fail when response exceeds limit")
}

func TestMCPPluginOffSkipsAllUpstreamRequests(t *testing.T) {
	loggerCtx, _, _ := testhandler.SetupTestHandler(t)

	r := require.New(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		t.Errorf("forced-off mode issued an upstream request: %s", req.URL.Path)
	}))
	t.Cleanup(server.Close)
	c, err := New(loggerCtx, config.ControllerConfig{URL: server.URL, MCPPluginMode: "off"})
	r.NoError(err)
	result, available, err := c.CallMCPTool(loggerCtx, "getReplayScripts", nil)
	r.NoError(err)
	r.False(available)
	r.Nil(result)
}

func TestReadBoundedAllowsExactLimit(t *testing.T) {
	r := require.New(t)

	got, err := readBounded(strings.NewReader("abcde"), 5)
	r.NoError(err, "readBounded()")
	r.Equal("abcde", string(got), "readBounded()")
}

func TestDoPreservesControllerBasePath(t *testing.T) {
	loggerCtx, _, _ := testhandler.SetupTestHandler(t)

	r := require.New(t)
	var gotPath, gotQuery string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("{}"))
	}))
	defer server.Close()

	c, err := New(loggerCtx, config.ControllerConfig{ID: "work", URL: server.URL + "/team-jenkins/"})
	r.NoError(err, "New()")
	status, _, _, err := c.Do(loggerCtx, http.MethodGet, "job/Folder/job/App/api/json", url.Values{"tree": {"name"}}, nil, nil)
	r.NoError(err, "Do()")
	r.Equal(http.StatusOK, status, "status")
	r.Equal("/team-jenkins/job/Folder/job/App/api/json", gotPath, "path")
	r.Equal("tree=name", gotQuery, "query")
}

func TestDoPreservesEscapedPathSegments(t *testing.T) {
	loggerCtx, _, _ := testhandler.SetupTestHandler(t)

	r := require.New(t)
	var gotPath, gotRequestURI string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotRequestURI = r.RequestURI
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("{}"))
	}))
	defer server.Close()

	c, err := New(loggerCtx, config.ControllerConfig{ID: "work", URL: server.URL})
	r.NoError(err, "New()")
	status, _, _, err := c.Do(loggerCtx, http.MethodGet, "job/Download%20Debs/api/json", url.Values{"tree": {"name"}}, nil, nil)
	r.NoError(err, "Do()")
	r.Equal(http.StatusOK, status, "status")
	r.Equal("/job/Download Debs/api/json", gotPath, "path")
	r.Equal("/job/Download%20Debs/api/json?tree=name", gotRequestURI, "request URI")
}

func TestDoAllowsConcurrentRequests(t *testing.T) {
	loggerCtx, _, _ := testhandler.SetupTestHandler(t)

	r := require.New(t)
	entered := make(chan string, 2)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		entered <- req.URL.Path
		<-release
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("{}"))
	}))
	defer server.Close()

	c, err := New(loggerCtx, config.ControllerConfig{ID: "work", URL: server.URL})
	r.NoError(err, "New()")

	ctx, cancel := context.WithTimeout(loggerCtx, 2*time.Second)
	defer cancel()
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for _, path := range []string{"api/json", "job/app/api/json"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, _, err := c.GetText(ctx, path, nil)
			errs <- err
		}()
	}

	for range 2 {
		select {
		case <-entered:
		case <-ctx.Done():
			r.FailNow("timed out waiting for concurrent requests to reach server")
		}
	}
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		r.NoError(err, "GetText()")
	}
}

func TestGetJSONClassifiesHTMLHTTPFailuresWithoutLeakingBody(t *testing.T) {
	for _, tc := range []struct {
		name   string
		code   apperrors.Code
		status int
	}{
		{name: "forbidden", code: apperrors.CodePermissionDenied, status: http.StatusForbidden},
		{name: "not found", code: apperrors.CodeNotFound, status: http.StatusNotFound},
		{name: "server error", code: apperrors.CodeJenkins, status: http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			loggerCtx, _, _ := testhandler.SetupTestHandler(t)

			r := require.New(t)
			const htmlBody = `<!doctype html><html><body><h1>Jenkins error</h1><p>secret-html-token</p></body></html>`
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(htmlBody))
			}))
			defer server.Close()

			c, err := New(loggerCtx, config.ControllerConfig{ID: "work", URL: server.URL})
			r.NoError(err, "New()")

			var out struct{}
			err = c.GetJSON(loggerCtx, "job/app/api/json", nil, &out)
			r.Error(err, "GetJSON() should fail for non-2xx HTML response")

			var appErr *apperrors.Error
			r.True(stderrors.As(err, &appErr), "GetJSON() error should be an application error")
			r.Equal(tc.code, appErr.Code, "error code")
			r.NotContains(fmt.Sprint(appErr.Detail), "<html", "error detail should not include raw HTML")
			r.NotContains(fmt.Sprint(appErr.Detail), "secret-html-token", "error detail should not leak response body")
			r.Equal(map[string]any{"status": tc.status}, appErr.Detail, "error detail")
		})
	}
}

func TestPostPreservesCrumbSessionCookie(t *testing.T) {
	loggerCtx, _, _ := testhandler.SetupTestHandler(t)

	r := require.New(t)
	var gotCookie string
	var gotCrumb string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/crumbIssuer/api/json":
			http.SetCookie(w, &http.Cookie{Name: "JSESSIONID", Value: "crumb-session", Path: "/"})
			_, _ = w.Write([]byte(`{"crumbRequestField":"Jenkins-Crumb","crumb":"crumb-value"}`))
		case "/job/app/build":
			if cookie, err := req.Cookie("JSESSIONID"); err == nil {
				gotCookie = cookie.Value
			}
			gotCrumb = req.Header.Get("Jenkins-Crumb")
			w.WriteHeader(http.StatusCreated)
		default:
			http.NotFound(w, req)
		}
	}))
	defer server.Close()

	c, err := New(loggerCtx, config.ControllerConfig{ID: "work", URL: server.URL})
	r.NoError(err, "New()")
	status, _, _, err := c.Post(loggerCtx, "job/app/build", nil, nil)
	r.NoError(err, "Post()")
	r.Equal(http.StatusCreated, status, "status")
	r.Equal("crumb-session", gotCookie, "crumb session cookie")
	r.Equal("crumb-value", gotCrumb, "crumb header")
}

func TestPostRefreshesCrumbSessionAfterForbidden(t *testing.T) {
	loggerCtx, _, _ := testhandler.SetupTestHandler(t)

	r := require.New(t)
	var crumbRequests int
	var buildRequests int
	var gotRetryCookie string
	var gotRetryCrumb string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/jenkins/crumbIssuer/api/json":
			crumbRequests++
			switch crumbRequests {
			case 1:
				http.SetCookie(w, &http.Cookie{Name: "JSESSIONID", Value: "stale-session", Path: "/jenkins"})
				_, _ = w.Write([]byte(`{"crumbRequestField":"Jenkins-Crumb","crumb":"stale-crumb"}`))
			default:
				http.SetCookie(w, &http.Cookie{Name: "JSESSIONID", Value: "fresh-session", Path: "/jenkins"})
				_, _ = w.Write([]byte(`{"crumbRequestField":"Jenkins-Crumb","crumb":"fresh-crumb"}`))
			}
		case "/jenkins/job/app/build":
			buildRequests++
			if buildRequests == 1 {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			if cookie, err := req.Cookie("JSESSIONID"); err == nil {
				gotRetryCookie = cookie.Value
			}
			gotRetryCrumb = req.Header.Get("Jenkins-Crumb")
			w.WriteHeader(http.StatusCreated)
		default:
			http.NotFound(w, req)
		}
	}))
	defer server.Close()

	c, err := New(loggerCtx, config.ControllerConfig{ID: "work", URL: server.URL + "/jenkins"})
	r.NoError(err, "New()")
	status, _, _, err := c.Post(loggerCtx, "job/app/build", nil, nil)
	r.NoError(err, "Post()")
	r.Equal(http.StatusCreated, status, "status")
	r.Equal(2, crumbRequests, "crumb requests")
	r.Equal(2, buildRequests, "build requests")
	r.Equal("fresh-session", gotRetryCookie, "retry crumb session cookie")
	r.Equal("fresh-crumb", gotRetryCrumb, "retry crumb header")
}

func TestEndpointURLBuildsFromEscapedPaths(t *testing.T) {
	loggerCtx, _, _ := testhandler.SetupTestHandler(t)

	r := require.New(t)

	c, err := New(loggerCtx, config.ControllerConfig{ID: "work", URL: "https://jenkins.example.com/team%20jenkins/"})
	r.NoError(err, "New()")

	got, err := c.endpointURL("job/Folder%20A/job/Download%20Debs/api/json", url.Values{"tree": {"name"}})
	r.NoError(err, "endpointURL()")

	want := "https://jenkins.example.com/team%20jenkins/job/Folder%20A/job/Download%20Debs/api/json?tree=name"
	r.Equal(want, got.String(), "endpointURL()")
}

func TestEndpointURLRejectsInvalidEscapedPath(t *testing.T) {
	loggerCtx, _, _ := testhandler.SetupTestHandler(t)

	r := require.New(t)

	c, err := New(loggerCtx, config.ControllerConfig{ID: "work", URL: "https://jenkins.example.com"})
	r.NoError(err, "New()")

	_, err = c.endpointURL("job/bad%zz/api/json", nil)
	r.Error(err, "endpointURL() should reject an invalid escaped path")
}

func TestRequestsUseOperationContextLogger(t *testing.T) {
	r := require.New(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	}))
	defer server.Close()
	startupCtx, startupHandler, _ := testhandler.SetupTestHandler(t)
	requestCtx, requestHandler, requestLogger := testhandler.SetupTestHandler(t)
	c, err := New(startupCtx, config.ControllerConfig{ID: "test", URL: server.URL})
	r.NoError(err)
	ctx := logging.WithLogger(requestCtx, requestLogger.With("request_id", "test-request"))
	_, _, _, err = c.Do(ctx, http.MethodGet, "api/json", nil, nil, nil)
	r.NoError(err)
	r.NotNil(startupHandler.FirstMatchingLogForAssert(func(record testhandler.LogRecord) bool { return record.Msg == "configured Jenkins controller" }))
	r.Nil(startupHandler.FirstMatchingLogForAssert(func(record testhandler.LogRecord) bool { return record.Msg == "sending Jenkins request" }))
	for _, message := range []string{"sending Jenkins request", "completed Jenkins request"} {
		record := requestHandler.FirstMatchingLogForAssert(func(record testhandler.LogRecord) bool { return record.Msg == message })
		r.NotNil(record)
		r.Equal("test-request", record["request_id"])
	}
}

func TestGetToWriterLimits(t *testing.T) {
	for _, chunked := range []bool{false, true} {
		for _, size := range []int{0, 4, 5} {
			t.Run(fmt.Sprintf("chunked=%t/size=%d", chunked, size), func(t *testing.T) {
				r := require.New(t)
				ctx, _, _ := testhandler.SetupTestHandler(t)
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					user, token, ok := req.BasicAuth()
					if !ok || user != "user" || token != "token" || req.URL.Path != "/jenkins/artifact" {
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					if chunked {
						w.(http.Flusher).Flush()
					}
					_, _ = io.WriteString(w, strings.Repeat("x", size))
				}))
				t.Cleanup(server.Close)
				c, err := New(ctx, config.ControllerConfig{URL: server.URL + "/jenkins", Username: "user", Token: "token"})
				r.NoError(err)
				var dst strings.Builder
				n, err := c.GetToWriter(ctx, "artifact", &dst, 4)
				if size > 4 {
					r.ErrorContains(err, "maximum download size")
				} else {
					r.NoError(err)
					r.Equal(int64(size), n)
					r.Equal(strings.Repeat("x", size), dst.String())
				}
				r.LessOrEqual(dst.Len(), 4)
			})
		}
	}
}

func TestGetToWriterPropagatesFailures(t *testing.T) {
	r := require.New(t)
	ctx, _, _ := testhandler.SetupTestHandler(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Length", "4")
		_, _ = io.WriteString(w, "ab")
	}))
	t.Cleanup(server.Close)
	c, err := New(ctx, config.ControllerConfig{URL: server.URL})
	r.NoError(err)
	var dst strings.Builder
	_, err = c.GetToWriter(ctx, "artifact", &dst, 4)
	r.ErrorIs(err, io.ErrUnexpectedEOF)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = c.GetToWriter(canceled, "artifact", &dst, 4)
	r.ErrorIs(err, context.Canceled)
}
