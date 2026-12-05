package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestWrapHandlerBlocksCrossSiteWrites(t *testing.T) {
	authUser, authPass = "", "" // the risky default: no login
	reached := false
	mux := http.NewServeMux()
	mux.HandleFunc("/api/prune", func(w http.ResponseWriter, r *http.Request) {
		reached = true
	})
	h := wrapHandler(mux)

	tests := []struct {
		name    string
		method  string
		headers map[string]string
		want    int
	}{
		{"cross-site POST from browser", "POST", map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		{"cross-origin POST, Origin header only", "POST", map[string]string{"Origin": "https://evil.example"}, http.StatusForbidden},
		{"same-origin POST from UI", "POST", map[string]string{"Sec-Fetch-Site": "same-origin"}, http.StatusOK},
		{"POST without browser headers (curl)", "POST", nil, http.StatusOK},
		{"cross-site GET", "GET", map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reached = false
			req := httptest.NewRequest(tt.method, "http://nas.local:8099/api/prune", nil)
			for k, v := range tt.headers {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tt.want {
				t.Fatalf("status = %d, want %d", rec.Code, tt.want)
			}
			if reached != (tt.want == http.StatusOK) {
				t.Fatalf("handler reached = %v", reached)
			}
		})
	}
}
