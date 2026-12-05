package main

import (
	"net"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// fakeDocker serves a minimal Docker API on a unix socket and records every
// mutating call as "METHOD path?query".
type fakeDocker struct {
	mu     sync.Mutex
	calls  []string
	failOn map[string]int // call prefix -> status code to return
}

func (f *fakeDocker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	call := r.Method + " " + r.URL.Path
	if r.URL.RawQuery != "" {
		call += "?" + r.URL.RawQuery
	}
	if r.Method == http.MethodGet && r.URL.Path == "/containers/old/json" {
		w.Write([]byte(`{"Id":"old","Name":"/app","Config":{"Image":"repo:latest"},"HostConfig":{}}`))
		return
	}
	f.mu.Lock()
	f.calls = append(f.calls, call)
	f.mu.Unlock()
	for prefix, code := range f.failOn {
		if strings.HasPrefix(call, prefix) {
			http.Error(w, `{"message":"boom"}`, code)
			return
		}
	}
	switch {
	case strings.HasPrefix(call, "POST /containers/create"):
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{"Id":"new"}`))
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func startFakeDocker(t *testing.T, failOn map[string]int) *fakeDocker {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "docker.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("unix sockets unavailable: %v", err)
	}
	f := &fakeDocker{failOn: failOn}
	srv := &http.Server{Handler: f}
	go srv.Serve(ln)
	oldSock := dockerSocket
	dockerSocket = sock
	t.Cleanup(func() {
		dockerSocket = oldSock
		srv.Close()
	})
	return f
}

func TestRecreateContainer(t *testing.T) {
	tests := []struct {
		name    string
		failOn  map[string]int
		wantErr bool
		want    []string
	}{
		{
			name: "success removes old container last",
			want: []string{
				"POST /containers/old/rename?name=app-image-watch-old",
				"POST /containers/old/stop?t=10",
				"POST /containers/create?name=app",
				"POST /containers/new/start",
				"DELETE /containers/old?force=true",
			},
		},
		{
			name:    "create failure restores old container",
			failOn:  map[string]int{"POST /containers/create": http.StatusInternalServerError},
			wantErr: true,
			want: []string{
				"POST /containers/old/rename?name=app-image-watch-old",
				"POST /containers/old/stop?t=10",
				"POST /containers/create?name=app",
				"POST /containers/old/rename?name=app",
				"POST /containers/old/start",
			},
		},
		{
			name:    "start failure removes new and restores old container",
			failOn:  map[string]int{"POST /containers/new/start": http.StatusInternalServerError},
			wantErr: true,
			want: []string{
				"POST /containers/old/rename?name=app-image-watch-old",
				"POST /containers/old/stop?t=10",
				"POST /containers/create?name=app",
				"POST /containers/new/start",
				"DELETE /containers/new?force=true",
				"POST /containers/old/rename?name=app",
				"POST /containers/old/start",
			},
		},
		{
			name:    "stop failure restores original name",
			failOn:  map[string]int{"POST /containers/old/stop": http.StatusInternalServerError},
			wantErr: true,
			want: []string{
				"POST /containers/old/rename?name=app-image-watch-old",
				"POST /containers/old/stop?t=10",
				"POST /containers/old/rename?name=app",
			},
		},
		{
			name:    "rename failure leaves container untouched",
			failOn:  map[string]int{"POST /containers/old/rename": http.StatusConflict},
			wantErr: true,
			want:    []string{"POST /containers/old/rename?name=app-image-watch-old"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := startFakeDocker(t, tt.failOn)
			err := recreateContainer("old", "repo:latest")
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if !reflect.DeepEqual(f.calls, tt.want) {
				t.Fatalf("calls:\n  got  %q\n  want %q", f.calls, tt.want)
			}
		})
	}
}
