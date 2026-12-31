package agentconnect

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func unauthorizedResponse(body string) *http.Response {
	return &http.Response{StatusCode: http.StatusUnauthorized, Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body))}
}

func TestUnauthorizedMessageBoundsAndFallback(t *testing.T) {
	const command = "Run release-control login --url https://control.test"
	for _, tc := range []struct {
		name, body, profile, token, want string
	}{
		{"message", `{"error":"unauthorized","message":"` + command + `","reason":"expired"}`, "default", "key", command},
		{"profile", `{"message":"` + command + `"}`, "work", "key", command + " Use --profile work."},
		{"empty", `{"message":""}`, "work", "key", ""},
		{"newline", `{"message":"first\nsecond"}`, "work", "key", ""},
		{"control", `{"message":"first\u0000second"}`, "work", "key", ""},
		{"line separator", `{"message":"first\u2028second"}`, "work", "key", ""},
		{"too long", `{"message":"` + strings.Repeat("x", 1001) + `"}`, "work", "key", ""},
		{"exact 8 KiB", `{"message":"ok","padding":"` + strings.Repeat("x", 8163) + `"}`, "work", "key", "ok Use --profile work."},
		{"oversized", `{"message":"ok","padding":"` + strings.Repeat("x", 8<<10) + `"}`, "work", "key", ""},
		{"not json", "unauthorized", "work", "key", ""},
		{"credential in message", `{"message":"key was denied"}`, "work", "key", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := unauthorizedResponse(tc.body)
			if got := unauthorizedMessage(response, tc.profile, tc.token); got != tc.want {
				t.Fatalf("message = %q, want %q", got, tc.want)
			}
			data, err := io.ReadAll(response.Body)
			if err != nil || string(data) != tc.body {
				t.Fatalf("fallback body changed: %q, %v", data, err)
			}
		})
	}
}

func TestBearerTransportUnauthorizedDoesNotReplaceCredential(t *testing.T) {
	calls := 0
	transport := bearerTransport{token: "hidden-key", profile: "work", next: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.Header.Get("Authorization") != "Bearer hidden-key" {
			t.Fatal("credential changed")
		}
		calls++
		if calls == 1 {
			return unauthorizedResponse(`{"message":"Sign in again."}`), nil
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("ok"))}, nil
	})}
	request, _ := http.NewRequest(http.MethodPost, "https://control.test/mcp", nil)
	_, err := transport.RoundTrip(request)
	var unauthorized unauthorizedError
	if !errors.As(err, &unauthorized) || unauthorized.Error() != "Sign in again. Use --profile work." || strings.Contains(err.Error(), "hidden-key") {
		t.Fatalf("unauthorized error: %v", err)
	}
	response, err := transport.RoundTrip(request)
	if err != nil || response.StatusCode != http.StatusOK || calls != 2 {
		t.Fatalf("subsequent call: %v, %v", response, err)
	}
	response.Body.Close()
}

func TestMCPInitialUnauthorizedServerMessageWithoutListener(t *testing.T) {
	setTestHome(t, t.TempDir())
	const endpoint = "http://127.0.0.1:1"
	if err := saveCredential(endpoint, "work", "private-key"); err != nil {
		t.Fatal(err)
	}
	prior := http.DefaultTransport
	http.DefaultTransport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		return unauthorizedResponse(`{"message":"Sign in again."}`), nil
	})
	t.Cleanup(func() { http.DefaultTransport = prior })
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err := RunMCP(ctx, []string{"--url", endpoint, "--profile", "work"}, strings.NewReader(""), io.Discard)
	if err == nil || err.Error() != "Sign in again. Use --profile work." {
		t.Fatalf("MCP startup error = %v", err)
	}
}

func TestDiscoveryTransportUnauthorizedServerMessage(t *testing.T) {
	transport := discoveryTransport{origin: "https://control.test", token: "private-key", profile: "work", next: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return unauthorizedResponse(`{"message":"Sign in again."}`), nil
	})}
	request, _ := http.NewRequest(http.MethodPost, "https://control.test/mcp", nil)
	_, err := transport.RoundTrip(request)
	var unauthorized unauthorizedError
	if !errors.As(err, &unauthorized) || unauthorized.Error() != "Sign in again. Use --profile work." {
		t.Fatalf("discovery 401 error = %v", err)
	}
}

func TestMCPUnauthorizedCallRecoversInSameSession(t *testing.T) {
	setTestHome(t, t.TempDir())
	server := mcp.NewServer(&mcp.Implementation{Name: "upstream", Version: "1"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "echo"}, func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil, nil
	})
	server.AddResource(&mcp.Resource{URI: "rcp://skill", Name: "skill"}, func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: "rcp://skill", Text: "ok"}}}, nil
	})
	server.AddPrompt(&mcp.Prompt{Name: "hello"}, func(context.Context, *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		return &mcp.GetPromptResult{Description: "ok"}, nil
	})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	var blocked atomic.Bool
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if blocked.Load() && r.Method == http.MethodPost {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			io.WriteString(w, `{"error":"unauthorized","message":"Sign in to keep this agent working.","login_command":"release-control login"}`)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	defer remote.Close()
	if err := saveCredential(remote.URL, "work", "persistent-key"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	proxyIn, clientOut := io.Pipe()
	clientIn, proxyOut := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- RunMCP(ctx, []string{"--url", remote.URL, "--profile", "work"}, proxyIn, proxyOut)
		proxyOut.Close()
	}()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, &mcp.IOTransport{Reader: clientIn, Writer: clientOut}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	blocked.Store(true)
	for _, call := range []func() error{
		func() error { _, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "echo"}); return err },
		func() error {
			_, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: "rcp://skill"})
			return err
		},
		func() error { _, err := session.GetPrompt(ctx, &mcp.GetPromptParams{Name: "hello"}); return err },
	} {
		if err := call(); err == nil || !strings.Contains(err.Error(), "Sign in to keep this agent working. Use --profile work.") {
			t.Fatalf("call did not show server message: %v", err)
		}
	}
	blocked.Store(false)
	if result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "echo"}); err != nil || result.Content[0].(*mcp.TextContent).Text != "ok" {
		t.Fatalf("session did not recover: %+v, %v", result, err)
	}
	session.Close()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("proxy did not exit")
	}
}

func TestWhoamiUnauthorizedServerMessage(t *testing.T) {
	setTestHome(t, t.TempDir())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"message":"Sign in again."}`)
	}))
	defer server.Close()
	if err := saveCredential(server.URL, "work", "secret-key"); err != nil {
		t.Fatal(err)
	}
	err := RunWhoami([]string{"--url", server.URL, "--profile", "work"}, &bytes.Buffer{})
	if err == nil || err.Error() != "Sign in again. Use --profile work." {
		t.Fatalf("whoami error = %v", err)
	}
}

func TestRemoteCommandsShowUnauthorizedMessageWithoutListener(t *testing.T) {
	setTestHome(t, t.TempDir())
	const endpoint = "http://127.0.0.1:1"
	const token = "private-agent-key"
	if err := saveCredential(endpoint, "work", token); err != nil {
		t.Fatal(err)
	}
	responseBody := `{"error":"unauthorized","message":"Sign in again.","reason":"expired","login_command":"release-control login"}`
	prior := http.DefaultTransport
	http.DefaultTransport = roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.Header.Get("Authorization") != "Bearer "+token && request.URL.Path != "/healthz" {
			t.Fatalf("wrong authorization on %s", request.URL.Path)
		}
		if request.URL.Path == "/healthz" {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("ok"))}, nil
		}
		return unauthorizedResponse(responseBody), nil
	})
	t.Cleanup(func() { http.DefaultTransport = prior })
	want := "Sign in again. Use --profile work."
	check := func(name string, err error) {
		t.Helper()
		if err == nil || err.Error() != want || strings.Contains(err.Error(), token) {
			t.Fatalf("%s error: %v", name, err)
		}
	}
	check("whoami", RunWhoami([]string{"--url", endpoint, "--profile", "work"}, io.Discard))
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	_, err = Install(context.Background(), Options{URL: endpoint, Workspace: t.TempDir(), Profile: "work", Harness: "claude", Executable: executable, ProductID: "p"})
	check("connect", err)
	_, err = productContextCheck(context.Background(), endpoint, token, "work", "p")
	check("doctor Product", err)
	var output map[string]any
	check("code index", (remoteIndex{endpoint: endpoint, token: token, profile: "work"}).call(context.Background(), "GET", "/api/code/status", nil, &output, 1024))
	skillDir := t.TempDir()
	writeFile(t, skillDir, "SKILL.md", "---\nname: team-worker\ndescription: Worker instructions\n---\nInstructions.\n")
	check("skill push", RunSkill(context.Background(), []string{"push", "--product", "p", "--dir", skillDir, "--url", endpoint, "--profile", "work"}, io.Discard))
	var doctor bytes.Buffer
	_ = RunDoctor(context.Background(), []string{"--url", endpoint, "--workspace", t.TempDir(), "--product-id", "p", "--profile", "work"}, &doctor)
	if !strings.Contains(doctor.String(), "FAIL Product exists ("+want+")") {
		t.Fatalf("doctor Product line missed server message:\n%s", doctor.String())
	}
	responseBody = `{"error":"unauthorized","message":"bad\nmessage"}`
	err = RunSkill(context.Background(), []string{"push", "--product", "p", "--dir", skillDir, "--url", endpoint, "--profile", "work"}, io.Discard)
	if err == nil || err.Error() != "upload skill: HTTP 401 unauthorized" {
		t.Fatalf("skill push fallback changed: %v", err)
	}
}
