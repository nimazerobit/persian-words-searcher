package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"persian-words-searcher/internal/search"
)

func newTestMux(t *testing.T) http.Handler {
	t.Helper()
	eng, err := search.LoadFromSQLite("words.db")
	if err != nil {
		t.Fatalf("LoadFromSQLite failed: %v", err)
	}
	srv, err := newServer(eng)
	if err != nil {
		t.Fatalf("newServer failed: %v", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", srv.handleIndex)
	mux.HandleFunc("/help", srv.handleHelp)
	mux.HandleFunc("/static/", srv.handleStatic)
	mux.HandleFunc("/search", srv.handleSearch)
	return mux
}

func TestPagesAndStaticAssets(t *testing.T) {
	mux := newTestMux(t)

	cases := []struct {
		path        string
		wantCode    int
		wantContain string
	}{
		{"/", http.StatusOK, "جستجوگر کلمات فارسی"},
		{"/help", http.StatusOK, "راهنمای جستجوگر کلمات فارسی"},
		{"/static/style.css", http.StatusOK, ""},
		{"/static/script.js", http.StatusOK, "allowOnlyPersian"},
		{"/nonexistent", http.StatusNotFound, ""},
		{"/static/missing.js", http.StatusNotFound, ""},
	}

	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != tc.wantCode {
			t.Errorf("GET %s: got status %d, want %d", tc.path, rec.Code, tc.wantCode)
		}
		if tc.wantContain != "" && !strings.Contains(rec.Body.String(), tc.wantContain) {
			t.Errorf("GET %s: body missing %q", tc.path, tc.wantContain)
		}
	}
}

func TestSearchHandlerJSON(t *testing.T) {
	mux := newTestMux(t)

	type searchResp struct {
		Results  []string `json:"results"`
		Count    int      `json:"count"`
		ServerMs int64    `json:"server_ms"`
		Error    string   `json:"error"`
		Fields   []string `json:"fields"`
	}

	// 1. Validation error response
	req := httptest.NewRequest(http.MethodGet, "/search", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	var errResp searchResp
	if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if errResp.Error == "" || len(errResp.Fields) != 3 {
		t.Fatalf("unexpected validation response: %+v", errResp)
	}

	// 2. Valid search response
	q := url.Values{}
	q.Set("letters", "ابرتس")
	q.Set("category", "همه")
	req = httptest.NewRequest(http.MethodGet, "/search?"+q.Encode(), nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	var okResp searchResp
	if err := json.Unmarshal(rec.Body.Bytes(), &okResp); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if okResp.Count != 33 || len(okResp.Results) != 33 {
		t.Fatalf("expected 33 results, got count=%d len=%d", okResp.Count, len(okResp.Results))
	}
}

func TestAppendJSONStringEscaping(t *testing.T) {
	var buf bytes.Buffer
	appendJSONString(&buf, "a\"b\\c\nd\te\x01")
	var decoded string
	if err := json.Unmarshal(buf.Bytes(), &decoded); err != nil {
		t.Fatalf("escaped string is invalid JSON (%s): %v", buf.String(), err)
	}
	if decoded != "a\"b\\c\nd\te\x01" {
		t.Fatalf("roundtrip mismatch: got %q", decoded)
	}
}

func TestLoadDotEnv(t *testing.T) {
	envPath := filepath.Join(t.TempDir(), ".env")
	content := `
# Comment line
ADDR=0.0.0.0:8080
export UNIX_SOCKET="/run/persianwordssearcher/web.sock"
SOCKET_MODE='0660'
EXISTING_VAR=from_file
`
	if err := os.WriteFile(envPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	// Ensure cleanup of env vars set during test.
	t.Setenv("EXISTING_VAR", "from_os")
	for _, k := range []string{"ADDR", "UNIX_SOCKET", "SOCKET_MODE"} {
		old, had := os.LookupEnv(k)
		_ = os.Unsetenv(k)
		k, old, had := k, old, had
		t.Cleanup(func() {
			if had {
				_ = os.Setenv(k, old)
			} else {
				_ = os.Unsetenv(k)
			}
		})
	}

	if err := loadDotEnv(envPath); err != nil {
		t.Fatalf("loadDotEnv failed: %v", err)
	}

	if got := os.Getenv("ADDR"); got != "0.0.0.0:8080" {
		t.Fatalf("ADDR=%q, want 0.0.0.0:8080", got)
	}
	if got := os.Getenv("UNIX_SOCKET"); got != "/run/persianwordssearcher/web.sock" {
		t.Fatalf("UNIX_SOCKET=%q, want /run/persianwordssearcher/web.sock", got)
	}
	if got := os.Getenv("SOCKET_MODE"); got != "0660" {
		t.Fatalf("SOCKET_MODE=%q, want 0660", got)
	}
	if got := os.Getenv("EXISTING_VAR"); got != "from_os" {
		t.Fatalf("EXISTING_VAR=%q, want from_os (OS env should take precedence)", got)
	}

	// Missing .env should not error.
	if err := loadDotEnv(filepath.Join(t.TempDir(), "missing.env")); err != nil {
		t.Fatalf("expected nil for missing .env, got %v", err)
	}
}

func TestOpenListenerUnixSocket(t *testing.T) {
	sockPath := filepath.Join(t.TempDir(), "sub", "web.sock")
	t.Setenv("UNIX_SOCKET", sockPath)
	t.Setenv("SOCKET_MODE", "0660")

	ln, label, cleanup, err := openListener()
	if err != nil {
		if runtime.GOOS == "windows" && strings.Contains(err.Error(), "forbidden by its access permissions") {
			t.Skipf("skipping unix socket bind test on Windows sandbox: %v", err)
		}
		t.Fatalf("openListener unix failed: %v", err)
	}
	defer func() {
		_ = ln.Close()
		cleanup()
	}()

	if label != "unix://"+sockPath {
		t.Fatalf("unexpected label: got %q, want %q", label, "unix://"+sockPath)
	}

	mux := newTestMux(t)
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Shutdown(context.Background())

	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", sockPath)
			},
		},
	}
	resp, err := client.Get("http://unix/search?letters=ابرتس&category=همه")
	if err != nil {
		t.Fatalf("unix socket request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
}

func TestConcurrentHTTPRequests(t *testing.T) {
	mux := newTestMux(t)
	q := url.Values{}
	q.Set("letters", "ابرتسمین")
	q.Set("category", "همه")
	target := "/search?" + q.Encode()

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				req := httptest.NewRequest(http.MethodGet, target, nil)
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					t.Errorf("unexpected status %d", rec.Code)
					return
				}
			}
		}()
	}
	wg.Wait()
}
