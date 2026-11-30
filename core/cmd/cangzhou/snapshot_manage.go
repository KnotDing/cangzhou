package main

import (
	"context"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"time"
)

const manualSnapshotPin = "cangzhou"

func (s Snapshot) CangzhouPinned() bool {
	for _, p := range s.Pins {
		if p == manualSnapshotPin {
			return true
		}
	}
	return false
}

func (s Snapshot) OtherPins() bool {
	for _, p := range s.Pins {
		if p != manualSnapshotPin {
			return true
		}
	}
	return false
}

// Verify the manifest ID against the same current repository listing shown in
// the UI. Root object IDs may be shared by multiple snapshots and cannot be
// used for mutation.
func (a *App) findListedSnapshot(cfg Config, id string) (Snapshot, error) {
	if !snapshotManifestID.MatchString(id) {
		return Snapshot{}, errors.New("快照编号无效")
	}
	snapshots, err := a.list(cfg)
	if err != nil {
		return Snapshot{}, err
	}
	for _, s := range snapshots {
		if s.ID == id {
			return s, nil
		}
	}
	return Snapshot{}, errors.New("快照不存在或已不在当前仓库列表中")
}

func (a *App) pinSnapshot(w http.ResponseWriter, r *http.Request) {
	if err := a.post(r); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	job, id, action := r.PostForm.Get("job"), r.PostForm.Get("id"), r.PostForm.Get("action")
	activity := "固定快照"
	if action == "unpin" {
		activity = "取消固定快照"
	} else if action != "pin" {
		http.Error(w, "无效操作", http.StatusBadRequest)
		return
	}
	cfg, err := a.acquire(activity, job)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	message := ""
	defer func() { a.release(message) }()
	s, err := a.findListedSnapshot(cfg, id)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	flag := "--add"
	if action == "unpin" {
		flag = "--remove"
	}
	ctx, cancel := context.WithTimeout(a.ctx, 2*time.Minute)
	defer cancel()
	if _, err = a.run(ctx, cfg, "snapshot", "pin", flag, manualSnapshotPin, "--", s.ID); err != nil {
		message = "快照固定状态更新失败：" + err.Error()
	} else if action == "pin" {
		message = "快照已固定。"
	} else if s.OtherPins() {
		message = "已取消藏舟固定；该快照仍有其他固定标记。"
	} else {
		message = "已取消固定，快照可能在后续保留策略清理时被删除。"
	}
	http.Redirect(w, r, base+"/snapshots?job="+url.QueryEscape(job), http.StatusSeeOther)
}

var confirmSnapshotDeletePage = template.Must(template.New("snapshot-delete").Parse(`<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>删除快照 · 藏舟</title>` + styles + `</head><body><div class="shell">` + navHeader("") + `<main class="main"><a class="back" href="/app/cangzhou/snapshots?job={{.Job.ID}}">← 返回历史快照</a><section class="card"><h1>确认删除快照</h1><p>快照时间：{{.Snapshot.Start.Format "2006-01-02 15:04:05"}}</p><p class="path">来源：{{.Snapshot.Source.User}}@{{.Snapshot.Source.Host}}:{{.Snapshot.Source.Path}}</p><p class="path">快照编号：{{.Snapshot.ID}}</p><div class="tip warning">删除不可撤销。共享仓库中的其他任务也可能使用此快照；此操作不会删除源文件。空间可能在后续仓库维护时才释放。</div><form method="post" action="/app/cangzhou/snapshots/delete"><input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="job" value="{{.Job.ID}}"><input type="hidden" name="id" value="{{.Snapshot.ID}}"><p class="tip delete-progress" data-delete-progress role="status" aria-live="polite" hidden>正在删除快照，请稍候…</p><div class="actions"><button class="btn danger">确认删除</button><a class="btn secondary" data-delete-cancel href="/app/cangzhou/snapshots?job={{.Job.ID}}">取消</a></div></form></section></main></div></body></html>`))

func (a *App) deleteSnapshot(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, "请求方法不支持", http.StatusMethodNotAllowed)
		return
	}
	job, id := r.URL.Query().Get("job"), r.URL.Query().Get("id")
	if r.Method == http.MethodPost {
		if err := a.post(r); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		job, id = r.PostForm.Get("job"), r.PostForm.Get("id")
	}
	cfg, err := a.acquire("删除快照", job)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	message := ""
	defer func() { a.release(message) }()
	s, err := a.findListedSnapshot(cfg, id)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if len(s.Pins) != 0 {
		http.Error(w, "快照已固定，请先移除所有固定标记", http.StatusConflict)
		return
	}
	if r.Method == http.MethodGet {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = confirmSnapshotDeletePage.Execute(w, struct {
			Job      Config
			Snapshot Snapshot
			CSRF     string
		}{cfg, s, a.csrf})
		return
	}
	ctx, cancel := context.WithTimeout(a.ctx, 2*time.Minute)
	defer cancel()
	if _, err = a.run(ctx, cfg, "snapshot", "delete", "--delete", "--", s.ID); err != nil {
		message = "删除快照失败：" + err.Error()
	} else {
		message = "快照已删除；仓库空间可能在后续维护时才释放。"
	}
	http.Redirect(w, r, base+"/snapshots?job="+url.QueryEscape(job), http.StatusSeeOther)
}
