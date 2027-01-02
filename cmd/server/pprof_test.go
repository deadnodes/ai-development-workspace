package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	runtimepprof "runtime/pprof"
	"strconv"
	"strings"
	"testing"
	"time"

	"releasecontrol/internal/application"
	"releasecontrol/internal/persistence"
	"releasecontrol/internal/transport"
)

func TestPprofPortValidationBeforeStore(t *testing.T) {
	t.Setenv("RCP_PPROF_PORT", "")
	if port, err := pprofPort(); port != "" || err != nil {
		t.Fatalf("disabled: %q, %v", port, err)
	}
	for _, value := range []string{"0", "65536", "-1", "+1", " 6060", "6060 ", "1.0", "abc", "999999999999999999999"} {
		t.Setenv("RCP_PPROF_PORT", value)
		if _, err := pprofPort(); err == nil || !strings.Contains(err.Error(), "RCP_PPROF_PORT") {
			t.Fatalf("%q: %v", value, err)
		}
	}
	t.Setenv("RCP_PPROF_PORT", "6060")
	if port, err := pprofPort(); port != "6060" || err != nil {
		t.Fatalf("valid: %q, %v", port, err)
	}
	t.Setenv("RCP_PPROF_PORT", "bad")
	t.Setenv("RCP_DATA_PATH", filepath.Join(t.TempDir(), "no", "store.db"))
	if err := run(); err == nil || !strings.Contains(err.Error(), "RCP_PPROF_PORT") {
		t.Fatalf("run did not reject port before database open: %v", err)
	}
}

func TestPprofLoopbackAndPublicIsolation(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	stop := startPprof(strconv.Itoa(port))
	defer stop()
	address := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	for _, path := range []string{"/debug/pprof/", "/debug/pprof/heap", "/debug/pprof/allocs", "/debug/pprof/goroutine"} {
		response, err := http.Get("http://" + address + path)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != http.StatusOK {
			t.Fatalf("%s: %d", path, response.StatusCode)
		}
	}
	for _, path := range []string{"/debug/pprof/cmdline", "/debug/pprof/symbol"} {
		response, err := http.Get("http://" + address + path)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != http.StatusNotFound {
			t.Fatalf("%s: %d", path, response.StatusCode)
		}
	}
	checkPublicPprofAbsent(t)
	stop()
	client := &http.Client{Timeout: time.Second}
	if response, err := client.Get("http://" + address + "/debug/pprof/"); err == nil {
		response.Body.Close()
		t.Fatal("pprof port still answers after stop")
	}
}

func TestPprofBusyPortStop(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	port := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
	stop := startPprof(port)
	if stop == nil {
		t.Fatal("busy port returned no stop function")
	}
	stop()
	stop()
}

func TestPprofStopDuringProfile(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
	listener.Close()
	stop := startPprof(port)
	defer stop()
	client := &http.Client{Timeout: 5 * time.Second}
	requestDone := make(chan struct{})
	go func() {
		defer close(requestDone)
		response, err := client.Get("http://127.0.0.1:" + port + "/debug/pprof/profile?seconds=30")
		if err == nil {
			response.Body.Close()
		}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if err := runtimepprof.StartCPUProfile(io.Discard); err != nil {
			break // The HTTP profile request owns the CPU profiler.
		}
		runtimepprof.StopCPUProfile()
		if time.Now().After(deadline) {
			t.Fatal("profile request did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	started := time.Now()
	stop()
	if elapsed := time.Since(started); elapsed >= 5*time.Second {
		t.Fatalf("stop took %s", elapsed)
	}
	select {
	case <-requestDone:
	case <-time.After(5 * time.Second):
		t.Fatal("profile request did not end after stop")
	}
}

func checkPublicPprofAbsent(t *testing.T) {
	t.Helper()
	store, err := persistence.OpenSQLite(context.Background(), filepath.Join(t.TempDir(), "public.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	public := transport.New(application.New(store), transport.Options{LocalAdmin: true})
	request := httptest.NewRequest(http.MethodGet, "/debug/pprof/", nil)
	request.Host = "localhost"
	recorder := httptest.NewRecorder()
	public.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("public pprof route: %d", recorder.Code)
	}
}

func TestPprofHandlerRoutes(t *testing.T) {
	for _, path := range []string{"/debug/pprof/", "/debug/pprof/heap", "/debug/pprof/allocs", "/debug/pprof/goroutine", "/debug/pprof/profile?seconds=1", "/debug/pprof/trace?seconds=1"} {
		recorder := httptest.NewRecorder()
		pprofHandler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("%s: %d", path, recorder.Code)
		}
	}
	for _, path := range []string{"/debug/pprof/cmdline", "/debug/pprof/symbol"} {
		recorder := httptest.NewRecorder()
		pprofHandler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if recorder.Code != http.StatusNotFound {
			t.Fatalf("%s: %d", path, recorder.Code)
		}
	}
	checkPublicPprofAbsent(t)
}
