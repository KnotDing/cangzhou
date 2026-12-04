package main

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func freeMCPPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}
func TestMCPIndependentListener(t *testing.T) {
	a := &App{dir: t.TempDir(), csrf: "csrf", jobs: []Config{{ID: "job1", Name: "test"}}}
	enableTestMCP(a)
	defer a.stopMCPListener()
	if err := a.loadMCPListener(); err != nil || a.mcpServer != nil || a.mcpListenConfig.Enabled {
		t.Fatal("listener should default to disabled")
	}
	cfg := mcpListenerConfig{Enabled: true, Host: "127.0.0.1", Port: freeMCPPort(t)}
	if err := a.updateMCPListener(cfg); err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: 3 * time.Second}
	call := func(path, key, origin, body string) (int, string) {
		t.Helper()
		r, err := http.NewRequest("POST", "http://"+net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Content-Type", "application/json")
		if key != "" {
			r.Header.Set("Authorization", "Bearer "+key)
		}
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		resp, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	list := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_jobs","arguments":{}}}`
	if code, _ := call("/mcp", "", "", list); code != 401 {
		t.Fatalf("missing key %d", code)
	}
	if code, _ := call("/mcp", testMCPKey, "https://evil.example", list); code != 403 {
		t.Fatalf("origin %d", code)
	}
	if code, _ := call("/mcp/settings", testMCPKey, "", list); code != 404 {
		t.Fatalf("settings exposed %d", code)
	}
	if code, body := call("/mcp", testMCPKey, "", list); code != 200 || !strings.Contains(body, "job1") {
		t.Fatalf("list: %d %s", code, body)
	}
	pause := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"pause_job","arguments":{"job_id":"job1"}}}`
	if code, body := call("/mcp", testMCPKey, "", pause); code != 200 || strings.Contains(body, `"isError":true`) || !a.jobs[0].Paused {
		t.Fatalf("key-only write %d %s", code, body)
	}
	a.mu.Lock()
	a.mcpKeyEnabled = false
	a.mu.Unlock()
	if code, _ := call("/mcp", testMCPKey, "", list); code != 401 {
		t.Fatalf("revoked key %d", code)
	}
	a.stopMCPListener()
	restored := &App{dir: a.dir}
	enableTestMCP(restored)
	defer restored.stopMCPListener()
	if err := restored.loadMCPListener(); err != nil || restored.mcpServer == nil {
		t.Fatalf("restart: %v", err)
	}
	cfg.Enabled = false
	if err := restored.updateMCPListener(cfg); err != nil {
		t.Fatal(err)
	}
	client.CloseIdleConnections()
	if _, err := client.Get("http://" + net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port)) + "/mcp"); err == nil {
		t.Fatal("disabled listener still accepting")
	}
}

func TestMCPListenerFailureRollback(t *testing.T) {
	a := &App{dir: t.TempDir(), csrf: "csrf"}
	enableTestMCP(a)
	defer a.stopMCPListener()
	cfg := mcpListenerConfig{Enabled: true, Host: "127.0.0.1", Port: freeMCPPort(t)}
	if err := a.updateMCPListener(cfg); err != nil {
		t.Fatal(err)
	}
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	bad := cfg
	bad.Port = occupied.Addr().(*net.TCPAddr).Port
	if err := a.updateMCPListener(bad); err == nil {
		t.Fatal("occupied port accepted")
	}
	if a.mcpListenConfig != cfg || a.mcpServer == nil {
		t.Fatal("failed bind changed configuration")
	}
	b, err := os.ReadFile(filepath.Join(a.dir, "mcp-listener.json"))
	if err != nil {
		t.Fatal(err)
	}
	var saved mcpListenerConfig
	if json.Unmarshal(b, &saved) != nil || saved != cfg {
		t.Fatal("failed bind changed persisted configuration")
	}
	invalid := cfg
	invalid.Host = "example.test"
	if err := a.updateMCPListener(invalid); err == nil {
		t.Fatal("hostname accepted")
	}
	oldDir := a.dir
	a.dir = filepath.Join(oldDir, "missing")
	bad = cfg
	bad.Port = freeMCPPort(t)
	if err := a.updateMCPListener(bad); err == nil || a.mcpListenConfig != cfg {
		t.Fatal("failed save changed listener")
	}
	a.dir = oldDir
	form := url.Values{"csrf": {"bad"}, "host": {"127.0.0.1"}, "port": {"8341"}, "enabled": {"yes"}}
	r := httptest.NewRequest("POST", "/mcp/settings/listener", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	a.saveMCPListener(w, r)
	if w.Code != 400 || a.mcpListenConfig != cfg {
		t.Fatal("settings CSRF bypass")
	}
}
