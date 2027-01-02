package main

import (
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/pprof"
	"os"
	"strconv"
	"time"
)

func pprofPort() (string, error) {
	raw := os.Getenv("RCP_PPROF_PORT")
	if raw == "" {
		return "", nil
	}
	for _, digit := range raw {
		if digit < '0' || digit > '9' {
			return "", fmt.Errorf("RCP_PPROF_PORT must be a decimal port from 1 to 65535")
		}
	}
	port, err := strconv.Atoi(raw)
	if err != nil || port < 1 || port > 65535 {
		return "", fmt.Errorf("RCP_PPROF_PORT must be a decimal port from 1 to 65535")
	}
	return strconv.Itoa(port), nil
}

func pprofHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	mux.HandleFunc("/debug/pprof/cmdline", http.NotFound)
	mux.HandleFunc("/debug/pprof/symbol", http.NotFound)
	return mux
}

func startPprof(port string) func() {
	if port == "" {
		return func() {}
	}
	address := net.JoinHostPort("127.0.0.1", port)
	listener, err := net.Listen("tcp", address)
	if err != nil {
		slog.Warn("pprof listener unavailable", "address", address, "error", err)
		return func() {}
	}
	server := &http.Server{Handler: pprofHandler(), ReadHeaderTimeout: 5 * time.Second}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := server.Serve(listener); err != nil && err != http.ErrServerClosed {
			slog.Warn("pprof listener stopped", "error", err)
		}
	}()
	slog.Info("pprof listening", "address", address)
	return func() { _ = server.Close(); <-done }
}
