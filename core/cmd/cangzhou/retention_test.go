package main

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRetentionRealRepository(t *testing.T) {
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
	id := "0123456789abcdef"
	cfg := Config{ID: id, Name: "test", Source: src, LocalPath: repo, TargetPath: "repo", RepoPassword: "test-password-123", RetentionCount: 1, RetentionDays: 30}
	a := &App{dir: dir, kopia: binary, roots: []string{dir}, ctx: context.Background(), jobs: []Config{cfg}, proxyErrors: map[string]string{}}
	if _, err = a.prepareJob(id); err != nil {
		t.Fatal(err)
	}
	if _, err = a.connectRemote(context.Background(), &a.jobs[0], DAVConfig{Protocol: "local", URL: (&url.URL{Scheme: "file", Path: dir}).String()}, "create"); err != nil {
		t.Fatal(err)
	}
	cfg = a.jobs[0]
	create := func(tag, pin string, old bool) string {
		t.Helper()
		args := []string{"snapshot", "create", "--json", "--no-progress"}
		if tag != "" {
			args = append(args, "--tags", "cangzhoujob:"+tag)
		}
		if pin != "" {
			args = append(args, "--pin", pin)
		}
		if old {
			args = append(args, "--start-time", time.Now().Add(-40*24*time.Hour).UTC().Format("2006-01-02 15:04:05 MST"))
		}
		args = append(args, "--", src)
		out, e := a.run(context.Background(), cfg, args...)
		if e != nil {
			t.Fatalf("create snapshot: %v", e)
		}
		var s Snapshot
		if e = json.Unmarshal(out, &s); e != nil || !snapshotManifestID.MatchString(s.ID) {
			t.Fatalf("invalid snapshot: %q %v", out, e)
		}
		return s.ID
	}
	legacy := create("", "", false)
	other := create("abcdef0123456789", "", false)
	old := create(id, "", true)
	pinned := create(id, "keep", false)
	previous := create(id, "", false)
	ageOnly := cfg
	ageOnly.RetentionCount = 0
	if err := a.applyRetention(ageOnly, src, previous); err != nil {
		t.Fatal(err)
	}
	ageList, err := a.list(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range ageList {
		if s.ID == old {
			t.Fatal("expired snapshot not removed by age limit")
		}
	}
	if err = a.startBackup(id); err != nil {
		t.Fatal(err)
	}
	a.wg.Wait()
	if a.jobs[0].LastStatus != "success" || a.jobs[0].RetentionError != "" {
		t.Fatalf("backup or cleanup: %s %s", a.jobs[0].LastStatus, a.jobs[0].RetentionError)
	}
	all, err := a.list(cfg)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, s := range all {
		got[s.ID] = true
	}
	if !got[legacy] || !got[other] || !got[pinned] || got[old] || got[previous] {
		t.Fatalf("unexpected retained snapshots: %+v", got)
	}
	if len(got) != 4 {
		t.Fatalf("expected legacy, other, pinned and new snapshot, got %d", len(got))
	}
	reloaded := &App{dir: dir}
	if err := reloaded.loadJobs(); err != nil || len(reloaded.jobs) != 1 || reloaded.jobs[0].RetentionCount != 1 || reloaded.jobs[0].RetentionDays != 30 {
		t.Fatalf("settings lost after restart: %v", err)
	}
}

func TestRetentionFailurePersistsWithoutChangingBackupResult(t *testing.T) {
	dir, exe := fakeKopia(t, `case "$1 $2" in
"snapshot create") printf '{"id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}' ;;
"snapshot list") echo 'list failed' >&2; exit 1 ;;
*) printf '[]' ;;
esac`)
	src, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	id := "0123456789abcdef"
	a := &App{dir: dir, kopia: exe, roots: []string{src}, ctx: context.Background(), jobs: []Config{{ID: id, Name: "test", Source: src, RetentionCount: 1}}, proxyErrors: map[string]string{}}
	if _, err = a.prepareJob(id); err != nil {
		t.Fatal(err)
	}
	if err = a.startBackup(id); err != nil {
		t.Fatal(err)
	}
	a.wg.Wait()
	if a.jobs[0].LastStatus != "success" || !strings.Contains(a.jobs[0].RetentionError, "读取快照失败") {
		t.Fatalf("unexpected status %q error %q", a.jobs[0].LastStatus, a.jobs[0].RetentionError)
	}
	b := &App{dir: dir}
	if err = b.loadJobs(); err != nil || len(b.jobs) != 1 || b.jobs[0].RetentionError == "" {
		t.Fatalf("cleanup failure not persisted: %v", err)
	}
}

func TestRetentionRejectsInvalidListBeforeDeleting(t *testing.T) {
	dir, exe := fakeKopia(t, `if [ "$2" = list ]; then printf '[{"id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","source":{"path":"/src"},"startTime":"2026-01-01T00:00:00Z","tags":{"tag:cangzhoujob":"0123456789abcdef"}},{"id":"invalid","source":{"path":"/src"}}]'; else touch "$KOPIA_LOG_DIR/deleted"; fi`)
	a := &App{dir: dir, kopia: exe, ctx: context.Background()}
	id := "0123456789abcdef"
	if _, err := a.prepareJob(id); err != nil {
		t.Fatal(err)
	}
	err := a.applyRetention(Config{ID: id, RetentionCount: 1}, "/src", strings.Repeat("a", 32))
	if err == nil {
		t.Fatal("invalid list accepted")
	}
	if _, err := os.Stat(filepath.Join(dir, "jobs", id, "logs", "deleted")); !os.IsNotExist(err) {
		t.Fatal("deleted despite invalid list")
	}
}
