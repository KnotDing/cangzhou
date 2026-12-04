package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const testMCPKey = "0123456789abcdef0123456789abcdef"

func enableTestMCP(a *App) { a.mcpKeyHash = sha256.Sum256([]byte(testMCPKey)); a.mcpKeyEnabled = true }

func mcpRequest(a *App, body, token, origin string, trusted bool) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/mcp", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+testMCPKey)
	r.Header.Set("X-Trim-Isadmin", "true")
	r.Header.Set("X-Trim-Userid", "1")
	r.Header.Set("X-Cangzhou-CSRF", token)
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	r = r.WithContext(context.WithValue(r.Context(), peerKey{}, trusted))
	w := httptest.NewRecorder()
	a.auth(a.mcp)(w, r)
	return w
}

func TestMCPSecurityAndTools(t *testing.T) {
	a := &App{dir: t.TempDir(), csrf: "csrf-test", jobs: []Config{{ID: "job1", Name: "test", RepoPassword: "secret-repo", WebDAVPassword: "secret-dav"}}}
	enableTestMCP(a)
	list := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_jobs","arguments":{}}}`
	if w := mcpRequest(a, list, "", "", false); w.Code != 403 {
		t.Fatalf("untrusted peer: %d", w.Code)
	}
	if w := mcpRequest(a, list, "", "https://evil.example", true); w.Code != 403 {
		t.Fatalf("origin: %d", w.Code)
	}
	w := mcpRequest(a, list, "", "", true)
	if w.Code != 200 || strings.Contains(w.Body.String(), "secret-") || !strings.Contains(w.Body.String(), "job1") {
		t.Fatalf("list: %d %s", w.Code, w.Body.String())
	}
	pause := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"pause_job","arguments":{"job_id":"job1"}}}`
	if w = mcpRequest(a, pause, "wrong", "", true); w.Code != 403 || a.jobs[0].Paused {
		t.Fatal("write accepted without CSRF")
	}
	if w = mcpRequest(a, pause, "csrf-test", "", true); w.Code != 200 || !a.jobs[0].Paused || strings.Contains(w.Body.String(), `"isError":true`) {
		t.Fatalf("pause: %d %s", w.Code, w.Body.String())
	}
}

func TestMCPLifecycle(t *testing.T) {
	a := &App{csrf: "token"}
	enableTestMCP(a)
	w := mcpRequest(a, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`, "", "", true)
	var result map[string]any
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || result["result"] == nil {
		t.Fatalf("initialize: %s", w.Body.String())
	}
	w = mcpRequest(a, `{"jsonrpc":"2.0","method":"notifications/initialized"}`, "", "", true)
	if w.Code != 202 || w.Body.Len() != 0 {
		t.Fatalf("notification: %d %s", w.Code, w.Body.String())
	}
	w = mcpRequest(a, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, "", "", true)
	if !strings.Contains(w.Body.String(), "start_backup") || !strings.Contains(w.Body.String(), "browse_snapshot") || !strings.Contains(w.Body.String(), "snapshot_id") {
		t.Fatalf("tools: %s", w.Body.String())
	}
	w = mcpRequest(a, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"start_backup","arguments":{}}}`, "token", "", true)
	if !strings.Contains(w.Body.String(), `"isError":true`) {
		t.Fatalf("invalid arguments: %s", w.Body.String())
	}
}

func TestMCPBusyAndSaveFailure(t *testing.T) {
	a := &App{dir: t.TempDir() + "/missing", csrf: "token", busy: true, jobs: []Config{{ID: "job1", Name: "test"}}}
	enableTestMCP(a)
	call := func(name string) *httptest.ResponseRecorder {
		return mcpRequest(a, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+name+`","arguments":{"job_id":"job1"}}}`, "token", "", true)
	}
	if w := call("start_backup"); !strings.Contains(w.Body.String(), "已有任务") {
		t.Fatalf("busy backup: %s", w.Body.String())
	}
	if w := call("list_snapshots"); !strings.Contains(w.Body.String(), "已有任务") {
		t.Fatalf("busy snapshots: %s", w.Body.String())
	}
	if w := call("pause_job"); !strings.Contains(w.Body.String(), `"isError":true`) || a.jobs[0].Paused {
		t.Fatalf("failed save should roll back: %s", w.Body.String())
	}
}

func TestMCPKeyLifecycle(t *testing.T) {
	a := &App{dir: t.TempDir(), csrf: "csrf"}
	req := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	if w := mcpRequest(a, req, "", "", true); w.Code != 401 {
		t.Fatal("disabled key accepted")
	}
	save := func(action, csrf string) *httptest.ResponseRecorder {
		values := url.Values{"csrf": {csrf}, "action": {action}}
		r := httptest.NewRequest("POST", "/mcp/settings/save", strings.NewReader(values.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("X-Trim-Userid", "1")
		w := httptest.NewRecorder()
		a.saveMCPSettings(w, r)
		return w
	}
	show := func(user string) string {
		r := httptest.NewRequest("GET", "/mcp/settings", nil)
		r.Header.Set("X-Trim-Userid", user)
		w := httptest.NewRecorder()
		a.mcpSettings(w, r)
		if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("settings response invalid")
		}
		return w.Body.String()
	}
	if w := save("generate", "bad"); w.Code != 400 || a.mcpKeyEnabled {
		t.Fatal("invalid csrf accepted")
	}
	if w := save("save", "csrf"); w.Code != 400 || a.mcpKeyEnabled {
		t.Fatal("manual key accepted")
	}
	if w := save("generate", "csrf"); w.Code != 303 {
		t.Fatal("generate failed")
	}
	if strings.Contains(show("2"), `id="mcp-key"`) {
		t.Fatal("key leaked to another user")
	}
	html := show("1")
	match := regexp.MustCompile(`id="mcp-key" type="text" value="([0-9a-f]{64})"`).FindStringSubmatch(html)
	if len(match) != 2 {
		t.Fatal("generated key not shown")
	}
	key := match[1]
	if strings.Contains(show("1"), key) {
		t.Fatal("key shown twice")
	}
	stored, err := os.ReadFile(filepath.Join(a.dir, "mcp-key.sha256"))
	if err != nil || strings.Contains(string(stored), key) {
		t.Fatal("key stored in plaintext")
	}
	authenticate := func(app *App, token string) int {
		r := httptest.NewRequest("POST", "/mcp", strings.NewReader(req))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		app.serveMCP(w, r, false)
		return w.Code
	}
	if authenticate(a, key) != 200 {
		t.Fatal("generated key rejected")
	}
	restored := &App{dir: a.dir}
	if err := restored.loadMCPKey(); err != nil || authenticate(restored, key) != 200 {
		t.Fatal("key lost on restart")
	}
	if w := save("generate", "csrf"); w.Code != 303 || authenticate(a, key) != 401 {
		t.Fatal("rotation failed")
	}
	if w := save("disable", "csrf"); w.Code != 303 {
		t.Fatal("disable failed")
	}
	if strings.Contains(show("1"), `id="mcp-key"`) {
		t.Fatal("disabled key displayed")
	}
	restored = &App{dir: a.dir}
	if err := restored.loadMCPKey(); err != nil || restored.mcpKeyEnabled {
		t.Fatal("disable lost on restart")
	}
}

func TestMCPKeySaveFailurePreservesKey(t *testing.T) {
	a := &App{dir: t.TempDir() + "/missing", csrf: "csrf"}
	enableTestMCP(a)
	form := url.Values{"csrf": {"csrf"}, "action": {"disable"}}
	r := httptest.NewRequest("POST", "/mcp/settings/save", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	a.saveMCPSettings(w, r)
	if w.Code != 500 || !a.mcpKeyEnabled {
		t.Fatal("failed save changed key")
	}
	previous := a.mcpKeyHash
	form.Set("action", "generate")
	r = httptest.NewRequest("POST", "/mcp/settings/save", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("X-Trim-Userid", "1")
	w = httptest.NewRecorder()
	a.saveMCPSettings(w, r)
	if w.Code != 500 || !a.mcpKeyEnabled || a.mcpKeyHash != previous || len(a.mcpPendingKeys) != 0 {
		t.Fatal("failed generation changed existing key")
	}
}
