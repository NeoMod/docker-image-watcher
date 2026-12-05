package main

import (
	"net"
	"net/http"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// Regression test for the fd leak: repeated Docker API calls must reuse a
// bounded set of unix-socket connections instead of leaving one open per call.
func TestDockerAPIDoesNotLeakConnections(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "docker.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("unix sockets unavailable: %v", err)
	}

	var open atomic.Int64
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"RepoDigests":["repo@sha256:abc"]}`))
		}),
		ConnState: func(_ net.Conn, s http.ConnState) {
			switch s {
			case http.StateNew:
				open.Add(1)
			case http.StateClosed, http.StateHijacked:
				open.Add(-1)
			}
		},
	}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })

	oldSock := dockerSocket
	dockerSocket = sock
	t.Cleanup(func() {
		dockerSocket = oldSock
		dockerHTTP.Transport.(*http.Transport).CloseIdleConnections()
	})

	const calls = 50
	for i := 0; i < calls; i++ {
		if _, err := getImageDigest("img"); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}

	maxOpen := int64(dockerHTTP.Transport.(*http.Transport).MaxIdleConnsPerHost)
	deadline := time.Now().Add(2 * time.Second)
	for open.Load() > maxOpen && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := open.Load(); n > maxOpen {
		t.Fatalf("%d connections still open after %d calls; want <= %d", n, calls, maxOpen)
	}
}
