package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

// The gateway endpoint retains its administrator and CSRF checks. The separate
// TCP endpoint authenticates with a bearer key and does not use browser cookies.
func (a *App) mcp(w http.ResponseWriter, r *http.Request) {
	a.serveMCP(w, r, true)
}

func (a *App) serveMCP(w http.ResponseWriter, r *http.Request, gateway bool) {
	auth := r.Header.Values("Authorization")
	if len(auth) != 1 || !strings.HasPrefix(auth[0], "Bearer ") {
		w.Header().Set("WWW-Authenticate", `Bearer realm="cangzhou-mcp"`)
		http.Error(w, "需要 MCP 密钥", http.StatusUnauthorized)
		return
	}
	candidate := sha256.Sum256([]byte(strings.TrimPrefix(auth[0], "Bearer ")))
	a.mu.Lock()
	valid := a.mcpKeyEnabled && subtle.ConstantTimeCompare(candidate[:], a.mcpKeyHash[:]) == 1
	a.mu.Unlock()
	if !valid {
		http.Error(w, "MCP 密钥无效或未启用", http.StatusUnauthorized)
		return
	}
	if len(r.Header.Values("Origin")) != 0 {
		http.Error(w, "不支持浏览器来源", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if v := r.Header.Get("MCP-Protocol-Version"); v != "" && v != "2025-06-18" && v != "2025-03-26" {
		http.Error(w, "unsupported protocol version", 400)
		return
	}
	if !strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
		http.Error(w, "expected application/json", 415)
		return
	}
	var req struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Method  string          `json:"method"`
		Params  json.RawMessage `json:"params"`
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	if err := d.Decode(&req); err != nil {
		mcpReply(w, nil, nil, -32700, "Parse error")
		return
	}
	var extra any
	if d.Decode(&extra) != io.EOF || req.JSONRPC != "2.0" || req.Method == "" {
		mcpReply(w, req.ID, nil, -32600, "Invalid Request")
		return
	}
	if req.ID == nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	switch req.Method {
	case "initialize":
		mcpReply(w, req.ID, map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]string{"name": "cangzhou", "version": "1.0.0"}}, 0, "")
	case "ping":
		mcpReply(w, req.ID, map[string]any{}, 0, "")
	case "tools/list":
		mcpReply(w, req.ID, map[string]any{"tools": mcpTools()}, 0, "")
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if json.Unmarshal(req.Params, &p) != nil {
			mcpReply(w, req.ID, nil, -32602, "Invalid params")
			return
		}
		if gateway && (p.Name == "start_backup" || p.Name == "pause_job" || p.Name == "resume_job") {
			token := r.Header.Get("X-Cangzhou-CSRF")
			if len(token) == 0 || subtle.ConstantTimeCompare([]byte(token), []byte(a.csrf)) != 1 {
				http.Error(w, "CSRF 校验失败", 403)
				return
			}
		}
		result, err := a.mcpCall(p.Name, p.Arguments)
		if err != nil {
			mcpReply(w, req.ID, map[string]any{"content": []any{map[string]string{"type": "text", "text": err.Error()}}, "isError": true}, 0, "")
			return
		}
		b, err := json.Marshal(result)
		if err != nil {
			mcpReply(w, req.ID, nil, -32603, "Internal error")
			return
		}
		mcpReply(w, req.ID, map[string]any{"content": []any{map[string]string{"type": "text", "text": string(b)}}}, 0, "")
	default:
		mcpReply(w, req.ID, nil, -32601, "Method not found")
	}
}

func mcpReply(w http.ResponseWriter, id json.RawMessage, result any, code int, message string) {
	w.Header().Set("Content-Type", "application/json")
	if id == nil {
		id = json.RawMessage("null")
	}
	out := map[string]any{"jsonrpc": "2.0", "id": id}
	if code != 0 {
		out["error"] = map[string]any{"code": code, "message": message}
	} else {
		out["result"] = result
	}
	_ = json.NewEncoder(w).Encode(out)
}

func mcpTools() []map[string]any {
	specs := []struct {
		name, description string
		job               bool
	}{
		{"get_status", "获取应用运行状态和当前备份进度。", false},
		{"list_jobs", "列出备份任务及其状态，不返回凭据。", false},
		{"list_snapshots", "列出指定任务连接的仓库中的快照，包含时间和来源；共享仓库可能包含其他来源。", true},
		{"browse_snapshot", "浏览指定快照中的一级目录。按 list_snapshots 返回的快照编号和时间选择快照；结果不完整时不能断定文件不存在。", true},
		{"start_backup", "立即启动备份，返回启动结果；通过 get_status 查询进度。", true},
		{"pause_job", "暂停任务的后续调度，不取消正在运行的备份。", true},
		{"resume_job", "恢复任务调度。", true},
	}
	out := make([]map[string]any, 0, len(specs))
	for _, s := range specs {
		schema := map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false}
		if s.job {
			schema["properties"] = map[string]any{"job_id": map[string]string{"type": "string", "description": "备份任务 ID"}}
			schema["required"] = []string{"job_id"}
		}
		if s.name == "browse_snapshot" {
			schema["properties"] = map[string]any{
				"job_id":      map[string]string{"type": "string", "description": "备份任务 ID"},
				"snapshot_id": map[string]string{"type": "string", "description": "list_snapshots 返回的快照 ID（不是 rootEntry.obj）"},
				"path":        map[string]string{"type": "string", "description": "快照中的相对目录路径；省略或空字符串表示根目录"},
			}
			schema["required"] = []string{"job_id", "snapshot_id"}
		}
		out = append(out, map[string]any{"name": s.name, "description": s.description, "inputSchema": schema})
	}
	return out
}

func (a *App) mcpCall(name string, raw json.RawMessage) (any, error) {
	var args struct {
		JobID      string `json:"job_id"`
		SnapshotID string `json:"snapshot_id"`
		Path       string `json:"path"`
	}
	if len(raw) > 0 && string(raw) != "null" {
		d := json.NewDecoder(strings.NewReader(string(raw)))
		d.DisallowUnknownFields()
		if err := d.Decode(&args); err != nil {
			return nil, errors.New("无效参数")
		}
	}
	switch name {
	case "get_status":
		a.mu.Lock()
		defer a.mu.Unlock()
		v := map[string]any{"busy": a.busy, "activity": a.activity, "job_id": a.activeJob}
		if a.progress != nil {
			p := a.progressFor(a.progress.JobID)
			v["progress"] = p
		}
		return v, nil
	case "list_jobs":
		a.mu.Lock()
		defer a.mu.Unlock()
		jobs := make([]map[string]any, 0, len(a.jobs))
		for _, j := range a.jobs {
			entry := map[string]any{"id": j.ID, "name": j.Name, "source": j.Source, "paused": j.Paused, "interval_hours": j.IntervalHours, "next": j.Next, "last_started": j.LastStarted, "last_finished": j.LastFinished, "last_status": j.LastStatus, "storage_id": j.DAVID, "repository_path": j.TargetPath}
			if _, storage, ok := a.findDAV(j.DAVID); ok {
				entry["storage_name"] = storage.Name
				entry["storage_protocol"] = storage.Protocol
			}
			if j.LocalPath != "" {
				entry["local_repository_path"] = j.LocalPath
			}
			jobs = append(jobs, entry)
		}
		return jobs, nil
	case "list_snapshots":
		if args.JobID == "" {
			return nil, errors.New("缺少 job_id")
		}
		cfg, err := a.acquire("读取快照", args.JobID)
		if err != nil {
			return nil, err
		}
		defer a.release("")
		return a.list(cfg)
	case "browse_snapshot":
		if args.JobID == "" || args.SnapshotID == "" {
			return nil, errors.New("缺少 job_id 或 snapshot_id")
		}
		if _, ok := snapshotBrowsePath(args.Path); !ok {
			return nil, errors.New("无效目录路径")
		}
		cfg, err := a.acquire("浏览快照", args.JobID)
		if err != nil {
			return nil, err
		}
		defer a.release("")
		snapshot, err := a.findListedSnapshot(cfg, args.SnapshotID)
		if err != nil {
			return nil, err
		}
		if !objectID.MatchString(snapshot.Root.Obj) {
			return nil, errors.New("快照根目录无效")
		}
		objectPath := snapshot.Root.Obj
		if args.Path != "" {
			objectPath += "/" + args.Path
		}
		ctx, cancel := context.WithTimeout(a.ctx, 2*time.Minute)
		defer cancel()
		out, err := a.run(ctx, cfg, "list", "--long", "--no-error-summary", "--", objectPath)
		truncated := errors.Is(err, errOutputTooLarge)
		if err != nil && !truncated {
			return nil, err
		}
		listing := string(out)
		if truncated {
			if i := strings.LastIndexByte(listing, '\n'); i >= 0 {
				listing = listing[:i+1]
			} else {
				listing = ""
			}
		}
		parsed := snapshotBrowseEntries(args.Path, listing)
		entries := make([]map[string]any, 0, len(parsed))
		for _, entry := range parsed {
			if !utf8.ValidString(entry.Name) || !utf8.ValidString(entry.Path) {
				continue
			}
			entries = append(entries, map[string]any{"name": entry.Name, "path": entry.Path, "is_directory": entry.IsDir})
		}
		lines := 0
		for _, line := range strings.Split(listing, "\n") {
			if line != "" {
				lines++
			}
		}
		skipped := lines - len(entries)
		return map[string]any{"snapshot_id": args.SnapshotID, "path": args.Path, "entries": entries, "truncated": truncated, "skipped_entries": skipped, "incomplete": truncated || skipped > 0}, nil
	case "start_backup":
		if args.JobID == "" {
			return nil, errors.New("缺少 job_id")
		}
		if err := a.startBackup(args.JobID); err != nil {
			return nil, err
		}
		return map[string]string{"status": "started"}, nil
	case "pause_job", "resume_job":
		if args.JobID == "" {
			return nil, errors.New("缺少 job_id")
		}
		action := "pause"
		if name == "resume_job" {
			action = "resume"
		}
		form := url.Values{"csrf": {a.csrf}, "job": {args.JobID}, "action": {action}}
		req := httptest.NewRequest(http.MethodPost, "/pause", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		a.pause(rec, req)
		if rec.Code != http.StatusSeeOther {
			return nil, fmt.Errorf("操作失败: %s", strings.TrimSpace(rec.Body.String()))
		}
		return map[string]string{"status": action}, nil
	default:
		return nil, errors.New("未知工具")
	}
}
