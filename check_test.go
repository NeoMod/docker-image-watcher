package main

import (
	"net"
	"net/http"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Concurrent triggers (scheduler, update buttons, prune) must never run
// overlapping scans: overlapping scans multiply Docker/registry traffic and the
// slower one can publish stale results over the newer one.
func TestRefreshDoesNotOverlap(t *testing.T) {
	var inFlight, maxInFlight atomic.Int32
	sock := filepath.Join(t.TempDir(), "docker.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("unix sockets unavailable: %v", err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := inFlight.Add(1)
		defer inFlight.Add(-1)
		for {
			m := maxInFlight.Load()
			if n <= m || maxInFlight.CompareAndSwap(m, n) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
		w.Write([]byte(`[]`))
	})}
	go srv.Serve(ln)
	defer srv.Close()
	oldSock := dockerSocket
	dockerSocket = sock
	defer func() { dockerSocket = oldSock }()

	app := &App{cooldowns: map[string]time.Time{}, containerErrors: map[string]string{}}
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			app.checkAll()
		}()
	}
	wg.Wait()

	if got := maxInFlight.Load(); got != 1 {
		t.Fatalf("%d scans ran concurrently, want 1", got)
	}
}
