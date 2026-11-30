package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSnapshotManagementRealRepository(t *testing.T) {
	binary := os.Getenv("CANGZHOU_TEST_KOPIA")
	if binary == "" {
		t.Skip("requires CANGZHOU_TEST_KOPIA")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	src, repo := filepath.Join(dir, "source"), filepath.Join(dir, "repo")
	for _, p := range []string{src, repo} {
		if err := os.Mkdir(p, 0700); err != nil {
			t.Fatal(err)
		}
	}
	job := "0123456789abcdef"
	a := &App{dir: dir, kopia: binary, csrf: "token", roots: []string{dir}, ctx: context.Background(), jobs: []Config{{ID: job, Name: "test", Source: src, LocalPath: repo, TargetPath: "repo", RepoPassword: "test-password-123"}}, proxyErrors: map[string]string{}}
	if _, err = a.prepareJob(job); err != nil {
		t.Fatal(err)
	}
	if _, err = a.connectRemote(context.Background(), &a.jobs[0], DAVConfig{Protocol: "local", URL: (&url.URL{Scheme: "file", Path: dir}).String()}, "create"); err != nil {
		t.Fatal(err)
	}
	cfg := a.jobs[0]
	create := func() Snapshot {
		t.Helper()
		out, e := a.run(context.Background(), cfg, "snapshot", "create", "--json", "--no-progress", "--", src)
		if e != nil {
			t.Fatal(e)
		}
		var s Snapshot
		if e = json.Unmarshal(out, &s); e != nil {
			t.Fatal(e)
		}
		return s
	}
	first, second := create(), create()
	if first.ID == second.ID || first.Root.Obj != second.Root.Obj {
		t.Fatal("test requires distinct snapshots with identical roots")
	}
	post := func(handler http.HandlerFunc, id, action, csrf string) *httptest.ResponseRecorder {
		t.Helper()
		form := url.Values{"csrf": {csrf}, "job": {job}, "id": {id}, "action": {action}}
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		handler(w, r)
		return w
	}
	if w := post(a.pinSnapshot, first.ID, "pin", "bad"); w.Code != 400 {
		t.Fatalf("CSRF: %d", w.Code)
	}
	if w := post(a.pinSnapshot, first.Root.Obj, "pin", "token"); w.Code != 400 {
		t.Fatalf("root ID accepted: %d", w.Code)
	}
	if w := post(a.pinSnapshot, first.ID, "pin", "token"); w.Code != 303 {
		t.Fatalf("pin: %d %s", w.Code, w.Body.String())
	}
	listed, err := a.list(cfg)
	if err != nil {
		t.Fatal(err)
	}
	pinnedID := ""
	for _, s := range listed {
		if s.Start.Equal(first.Start) && s.CangzhouPinned() {
			pinnedID = s.ID
		}
		if s.ID == second.ID && len(s.Pins) != 0 {
			t.Fatal("pin affected wrong snapshot")
		}
	}
	if pinnedID == "" {
		t.Fatal("selected snapshot was not pinned")
	}
	if w := post(a.deleteSnapshot, pinnedID, "", "token"); w.Code != 409 {
		t.Fatalf("pinned snapshot deletion allowed: %d", w.Code)
	}
	if _, err = a.run(context.Background(), cfg, "snapshot", "pin", "--add", "external", "--", pinnedID); err != nil {
		t.Fatal(err)
	}
	listed, err = a.list(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range listed {
		if s.Start.Equal(first.Start) && s.CangzhouPinned() && s.OtherPins() {
			pinnedID = s.ID
		}
	}
	if w := post(a.pinSnapshot, pinnedID, "unpin", "token"); w.Code != 303 {
		t.Fatalf("unpin: %d", w.Code)
	}
	listed, err = a.list(cfg)
	if err != nil {
		t.Fatal(err)
	}
	firstID := ""
	for _, s := range listed {
		if s.Start.Equal(first.Start) && !s.CangzhouPinned() && s.OtherPins() {
			firstID = s.ID
		}
	}
	if firstID == "" {
		t.Fatal("external pin was not preserved")
	}
	if w := post(a.deleteSnapshot, firstID, "", "token"); w.Code != 409 {
		t.Fatal("external pin did not prevent deletion")
	}
	if _, err = a.run(context.Background(), cfg, "snapshot", "pin", "--remove", "external", "--", firstID); err != nil {
		t.Fatal(err)
	}
	listed, err = a.list(cfg)
	if err != nil {
		t.Fatal(err)
	}
	firstID = ""
	for _, s := range listed {
		if s.Start.Equal(first.Start) && len(s.Pins) == 0 {
			firstID = s.ID
		}
	}
	if firstID == "" {
		t.Fatal("snapshot still pinned")
	}
	w := httptest.NewRecorder()
	a.deleteSnapshot(w, httptest.NewRequest(http.MethodGet, "/snapshots/delete?job="+job+"&id="+firstID, nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), "确认删除快照") {
		t.Fatalf("confirmation: %d", w.Code)
	}
	if w := post(a.deleteSnapshot, firstID, "", "token"); w.Code != 303 {
		t.Fatalf("delete: %d", w.Code)
	}
	listed, err = a.list(cfg)
	if err != nil || len(listed) != 1 || listed[0].ID != second.ID {
		t.Fatalf("deleted wrong snapshot: %+v %v", listed, err)
	}
	if w := post(a.deleteSnapshot, firstID, "", "token"); w.Code != 400 {
		t.Fatalf("stale snapshot accepted: %d", w.Code)
	}
	page := httptest.NewRecorder()
	a.snapshots(page, httptest.NewRequest(http.MethodGet, "/snapshots?job="+job, nil))
	if page.Code != 200 || !strings.Contains(page.Body.String(), "快照已删除") {
		t.Fatalf("missing notice: %d", page.Code)
	}
	if _, err := a.acquire("执行备份", job); err != nil {
		t.Fatal(err)
	}
	if w := post(a.pinSnapshot, second.ID, "pin", "token"); w.Code != 409 {
		t.Fatalf("busy operation: %d", w.Code)
	}
	a.release("")
}
