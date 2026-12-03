package httpapi

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

func rawPost(t *testing.T, url, contentType, body string) (int, string, string) {
	t.Helper()
	resp, err := http.Post(url, contentType, strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST %s: %v", url, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header.Get("Content-Type"), string(b)
}

// Every account error must be JSON with an "error" field and the right status.
func TestReviewAccountInputEdges(t *testing.T) {
	srv := newTestBackend(t, noCatalog)
	reg := srv.URL + "/api/auth/register"
	cases := []struct {
		name, ct, body string
		want           int
	}{
		{"wrong JSON types", "application/json", `{"username":123,"password":true}`, 400},
		{"JSON array", "application/json", `["alice","secret123"]`, 400},
		{"null body", "application/json", `null`, 400},
		{"unicode username", "application/json", `{"username":"ålice","password":"secret123"}`, 400},
		{"SQL injection username", "application/json", `{"username":"x' OR '1'='1","password":"secret123"}`, 400},
		{"1 MB username", "application/json", `{"username":"` + strings.Repeat("a", 1<<20) + `","password":"secret123"}`, 400},
		{"form-encoded body", "application/x-www-form-urlencoded", `username=carol&password=secret123`, 400},
		{"extra fields ignored", "application/json", `{"username":"dave","password":"secret123","id":1,"role":"admin"}`, 201},
	}
	for _, c := range cases {
		code, ct, body := rawPost(t, reg, c.ct, c.body)
		if code != c.want || !strings.HasPrefix(ct, "application/json") {
			t.Errorf("%s: got %d %q %.80s, want %d JSON", c.name, code, ct, body, c.want)
		}
		if c.want >= 400 && !strings.Contains(body, `"error"`) {
			t.Errorf("%s: error body has no error field: %.80s", c.name, body)
		}
	}
	// "role":"admin" in the body must not leak into anything: the reply has only id/username.
	code, _, body := rawPost(t, srv.URL+"/api/auth/login", "application/json", `{"username":"dave","password":"secret123"}`)
	if code != 200 || strings.Contains(body, "admin") {
		t.Fatalf("login dave: %d %s", code, body)
	}
}

func TestReviewWrongMethodAndBadAuthHeaderAreJSON(t *testing.T) {
	srv := newTestBackend(t, noCatalog)
	register(t, srv.URL, "alice", "secret123")
	tok := login(t, srv.URL, "alice", "secret123")

	checks := []struct {
		method, path, auth string
		want               int
	}{
		{"GET", "/api/auth/login", "", 404},
		{"GET", "/api/library", "Bearer  " + tok, 401}, // double space
		{"GET", "/api/library", "bearer " + tok, 401},
		{"GET", "/api/library", "Bearer " + tok + " extra", 401},
		{"GET", "/api/library", "Bearer " + tok, 200},
	}
	for _, c := range checks {
		req, err := http.NewRequest(c.method, srv.URL+c.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if c.auth != "" {
			req.Header.Set("Authorization", c.auth)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != c.want || !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
			t.Errorf("%s %s auth=%.20q: got %d %q, want %d JSON", c.method, c.path, c.auth, resp.StatusCode, resp.Header.Get("Content-Type"), c.want)
		}
	}
}
