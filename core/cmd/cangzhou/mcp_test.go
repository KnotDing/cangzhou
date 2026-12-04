package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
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
	if !strings.Contains(w.Body.String(), "start_backup") {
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
		t.Fatalf("disabled key: %d", w.Code)
	}
	save := func(action, key, csrf string) *httptest.ResponseRecorder {
		values := url.Values{"csrf": {csrf}, "action": {action}, "key": {key}}
		r := httptest.NewRequest("POST", "/mcp/settings/save", strings.NewReader(values.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		a.saveMCPSettings(w, r)
		return w
	}
	if w := save("save", testMCPKey, "bad"); w.Code != 400 || a.mcpKeyEnabled {
		t.Fatal("invalid csrf accepted")
	}
	if w := save("save", "short", "csrf"); w.Code != 400 || a.mcpKeyEnabled {
		t.Fatal("weak length accepted")
	}
	if w := save("save", testMCPKey, "csrf"); w.Code != 303 {
		t.Fatalf("save: %d", w.Code)
	}
	if w := mcpRequest(a, req, "", "", true); w.Code != 200 {
		t.Fatalf("key rejected: %d", w.Code)
	}
	stored, err := os.ReadFile(filepath.Join(a.dir, "mcp-key.sha256"))
	if err != nil || strings.Contains(string(stored), testMCPKey) {
		t.Fatal("key stored in plaintext")
	}
	restored := &App{dir: a.dir}
	if err := restored.loadMCPKey(); err != nil {
		t.Fatal(err)
	}
	if w := mcpRequest(restored, req, "", "", true); w.Code != 200 {
		t.Fatal("key lost on restart")
	}
	if w := save("save", strings.Repeat("b", 32), "csrf"); w.Code != 303 {
		t.Fatal("rotation failed")
	}
	if w := mcpRequest(a, req, "", "", true); w.Code != 401 {
		t.Fatal("old key accepted")
	}
	if w := save("disable", "", "csrf"); w.Code != 303 {
		t.Fatal("disable failed")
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
}
