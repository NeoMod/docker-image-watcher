package main

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGetRemoteDigest(t *testing.T) {
	manifest := []byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[]}`)
	bodyDigest := fmt.Sprintf("sha256:%x", sha256.Sum256(manifest))
	const headerDigest = "sha256:1111111111111111111111111111111111111111111111111111111111111111"

	tests := []struct {
		name    string
		header  string
		body    []byte
		want    string
		wantErr bool
	}{
		{name: "uses Docker-Content-Digest header", header: headerDigest, body: manifest, want: headerDigest},
		{name: "falls back to sha256 of manifest body", body: manifest, want: bodyDigest},
		{name: "errors when header and body are both missing", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v2/team/app/manifests/1.0" {
					http.NotFound(w, r)
					return
				}
				if tt.header != "" {
					w.Header().Set("Docker-Content-Digest", tt.header)
				}
				w.Write(tt.body)
			}))
			defer srv.Close()
			oldClient := httpClient
			httpClient = srv.Client()
			defer func() { httpClient = oldClient }()
			t.Setenv("DOCKER_REGISTRY_AUTH", "")

			image := strings.TrimPrefix(srv.URL, "https://") + "/team/app:1.0"
			got, err := getRemoteDigest(image)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Fatalf("digest = %q, want %q", got, tt.want)
			}
		})
	}
}
