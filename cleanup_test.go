package main

import (
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Each container's status must cost one image inspect, not two.
func TestCheckAllInspectsEachImageOnce(t *testing.T) {
	const digest = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	reg := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Docker-Content-Digest", digest)
		w.Write([]byte(`{}`))
	}))
	defer reg.Close()
	oldClient := httpClient
	httpClient = reg.Client()
	defer func() { httpClient = oldClient }()
	t.Setenv("DOCKER_REGISTRY_AUTH", "")
	image := strings.TrimPrefix(reg.URL, "https://") + "/team/app:1.0"

	var inspects atomic.Int32
	sock := filepath.Join(t.TempDir(), "docker.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("unix sockets unavailable: %v", err)
	}
	docker := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/containers/json":
			w.Write([]byte(`[{"Id":"aaaaaaaaaaaaaaaa","Names":["/app"],"Image":"` + image + `","ImageID":"sha256:img"}]`))
		case strings.HasPrefix(r.URL.Path, "/images/"):
			inspects.Add(1)
			w.Write([]byte(`{"RepoDigests":["team/app@` + digest + `"]}`))
		default:
			http.NotFound(w, r)
		}
	})}
	go docker.Serve(ln)
	defer docker.Close()
	oldSock := dockerSocket
	dockerSocket = sock
	defer func() { dockerSocket = oldSock }()

	app := &App{cooldowns: map[string]time.Time{}, containerErrors: map[string]string{}}
	app.checkAll()

	if len(app.images) != 1 || len(app.images[0].Containers) != 1 {
		t.Fatalf("unexpected images: %+v", app.images)
	}
	if got := app.images[0].Containers[0].Status; got != "uptodate" {
		t.Fatalf("status = %q, want uptodate", got)
	}
	if got := inspects.Load(); got != 1 {
		t.Fatalf("%d image inspects for one container, want 1", got)
	}
}

func TestIsRateLimitError(t *testing.T) {
	tests := []struct {
		msg  string
		want bool
	}{
		{"registry returned 429", true},
		{"registry returned 429 after auth", true},
		{"pull failed: 429 Too Many Requests", true},
		{"toomanyrequests: You have reached your pull rate limit", true},
		{"create: daemon returned 409 Conflict: name app-429 in use", false},
		{"no digest found for sha256:4290aa", false},
	}
	for _, tt := range tests {
		if got := IsRateLimitError(errors.New(tt.msg)); got != tt.want {
			t.Errorf("IsRateLimitError(%q) = %v, want %v", tt.msg, got, tt.want)
		}
	}
}

func TestFailedLoginEntriesExpire(t *testing.T) {
	oldUser, oldPass := authUser, authPass
	authUser, authPass = "admin", "secret"
	defer func() { authUser, authPass = oldUser, oldPass }()

	loginMu.Lock()
	failCount = map[string]*failEntry{
		"10.0.0.1": {count: 3, last: time.Now().Add(-2 * time.Minute)},
		"10.0.0.2": {count: 1, last: time.Now()},
	}
	loginMu.Unlock()

	req := httptest.NewRequest(http.MethodPost, "/api/login", strings.NewReader(`{"user":"admin","pass":"wrong"}`))
	req.RemoteAddr = "10.0.0.3:1234"
	handleLogin(httptest.NewRecorder(), req)

	loginMu.Lock()
	defer loginMu.Unlock()
	if _, ok := failCount["10.0.0.1"]; ok {
		t.Error("stale entry 10.0.0.1 was not removed")
	}
	if _, ok := failCount["10.0.0.2"]; !ok {
		t.Error("recent entry 10.0.0.2 was removed")
	}
	if _, ok := failCount["10.0.0.3"]; !ok {
		t.Error("new failed attempt 10.0.0.3 was not recorded")
	}
}
