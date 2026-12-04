package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestMCPBrowseSnapshot(t *testing.T) {
	dir, exe := fakeKopia(t, `
if [ "$1" = snapshot ]; then
 printf '%s\n' '[{"id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","startTime":"2026-01-02T00:00:00Z","rootEntry":{"obj":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}}]'
elif [ "$1" = list ]; then
 case "$5" in
  bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb) printf '%s\n' 'drwxr-xr-x            4 2026-11-14 10:28:25 CST kab29a9a7359a0421991429181b4eb9e5  资料/' ;;
  bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb/资料) printf '%s\n' '-rw-r--r--            4 2026-11-14 10:28:25 CST ff2652f8d47820026d9fe10bfd104c3b   file.txt' 'lrwxrwxrwx            0 2026-11-14 10:28:25 CST ff2652f8d47820026d9fe10bfd104c3b   link' ;;
  bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb/large) awk 'BEGIN { for (i=0; i<100000; i++) print "a long listing entry with some file information" }' ;;
  *) exit 1 ;;
 esac
else exit 1; fi`)
	id := "0123456789abcdef"
	a := &App{dir: dir, kopia: exe, ctx: context.Background(), jobs: []Config{{ID: id, Name: "工作", DAVID: "abcdef0123456789", TargetPath: "repo", RepoPassword: "do-not-expose"}}, davs: []DAVConfig{{ID: "abcdef0123456789", Name: "归档", Protocol: "sftp", Password: "do-not-expose"}}}
	if _, err := a.prepareJob(id); err != nil {
		t.Fatal(err)
	}
	jobResult, err := a.mcpCall("list_jobs", nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(jobResult)
	if !strings.Contains(string(b), `"storage_name":"归档"`) || !strings.Contains(string(b), `"repository_path":"repo"`) || strings.Contains(string(b), "do-not-expose") {
		t.Fatal("repository metadata or secrecy")
	}
	args := func(path, snapshot string) json.RawMessage {
		b, _ := json.Marshal(map[string]string{"job_id": id, "snapshot_id": snapshot, "path": path})
		return b
	}
	snapshot := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	result, err := a.mcpCall("browse_snapshot", args("", snapshot))
	if err != nil {
		t.Fatal(err)
	}
	b, _ = json.Marshal(result)
	if !strings.Contains(string(b), `"path":"资料"`) || !strings.Contains(string(b), `"incomplete":false`) {
		t.Fatal("root listing")
	}
	result, err = a.mcpCall("browse_snapshot", args("资料", snapshot))
	if err != nil {
		t.Fatal(err)
	}
	b, _ = json.Marshal(result)
	if !strings.Contains(string(b), `"path":"资料/file.txt"`) || !strings.Contains(string(b), `"skipped_entries":1`) || !strings.Contains(string(b), `"incomplete":true`) {
		t.Fatal("nested listing and skipped entry")
	}
	result, err = a.mcpCall("browse_snapshot", args("large", snapshot))
	if err != nil {
		t.Fatal(err)
	}
	b, _ = json.Marshal(result)
	if !strings.Contains(string(b), `"truncated":true`) || !strings.Contains(string(b), `"incomplete":true`) {
		t.Fatal("truncated result")
	}
	for _, tc := range []struct{ path, id string }{{"../etc", snapshot}, {"", "cccccccccccccccccccccccccccccccc"}, {"", "-invalid"}} {
		if _, err = a.mcpCall("browse_snapshot", args(tc.path, tc.id)); err == nil {
			t.Fatal("invalid path or unknown snapshot accepted")
		}
	}
	a.mu.Lock()
	a.busy = true
	a.mu.Unlock()
	if _, err = a.mcpCall("browse_snapshot", args("", snapshot)); err == nil {
		t.Fatal("busy repository accepted")
	}
}
