package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGuardRejectsForeignHostAndOrigin(t *testing.T) {
	env := newTestEnv(t)

	cases := []struct {
		name   string
		host   string
		origin string
		want   int
	}{
		{"loopback no origin", "127.0.0.1:9090", "", http.StatusOK},
		{"localhost same origin", "localhost:9090", "http://localhost:9090", http.StatusOK},
		{"foreign host", "evil.example", "", http.StatusForbidden},
		{"foreign origin", "127.0.0.1:9090", "http://evil.example", http.StatusForbidden},
		{"null origin", "127.0.0.1:9090", "null", http.StatusForbidden},
		{"mismatched port", "127.0.0.1:9090", "http://127.0.0.1:9191", http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/notify",
				strings.NewReader(`{"topic":"workspace:alpha","type":"changed"}`))
			req.Host = tc.host
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			rec := httptest.NewRecorder()
			env.mux.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d; body: %s", rec.Code, tc.want, rec.Body.String())
			}
		})
	}
}

func TestNotifyRejectsNonLocalNavigateURL(t *testing.T) {
	b := NewBroker()
	ch, unsub := b.Subscribe("home")
	defer unsub()
	handler := handleNotify(b)

	for _, target := range []string{
		"https://evil.example/",
		"//evil.example/",
		`/\evil.example/`,
		"/\tevil.example/",
		"",
	} {
		body, _ := json.Marshal(map[string]string{"type": "navigate", "url": target})
		req := httptest.NewRequest(http.MethodPost, "/api/notify", strings.NewReader(string(body)))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("url %q: status = %d, want 400", target, rec.Code)
		}
		select {
		case ev := <-ch:
			t.Fatalf("url %q: unexpected broadcast %+v", target, ev)
		default:
		}
	}
}
