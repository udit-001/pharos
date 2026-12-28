package cli

import (
	"net"
	"net/http"
	"sync"
	"testing"
	"time"
)

func TestIsServerRunningHungPort(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port

	var mu sync.Mutex
	var conns []net.Conn
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
		}
	}()
	defer func() {
		mu.Lock()
		for _, c := range conns {
			c.Close()
		}
		mu.Unlock()
	}()

	start := time.Now()
	if isServerRunning(port) {
		t.Fatal("hung port reported as running")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("probe took %v, want bounded by its timeout", d)
	}
}

func TestIsServerRunningHitsHealthz(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port

	var mu sync.Mutex
	var path string
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		path = r.URL.Path
		mu.Unlock()
		if r.URL.Path != "/healthz" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	})}
	go srv.Serve(ln)
	defer srv.Close()

	if !isServerRunning(port) {
		t.Fatal("live health endpoint reported as down")
	}
	mu.Lock()
	got := path
	mu.Unlock()
	if got != "/healthz" {
		t.Fatalf("probe path = %q, want /healthz", got)
	}
}

func TestIsServerRunningRefusedPort(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	if isServerRunning(port) {
		t.Fatalf("closed port %d reported as running", port)
	}
}
