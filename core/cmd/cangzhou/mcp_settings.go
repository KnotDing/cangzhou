package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"html/template"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

func (a *App) loadMCPKey() error {
	b, err := os.ReadFile(filepath.Join(a.dir, "mcp-key.sha256"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(b) == 0 {
		return nil
	}
	sum, err := hex.DecodeString(string(b))
	if err != nil || len(sum) != sha256.Size {
		return errors.New("invalid MCP key hash")
	}
	copy(a.mcpKeyHash[:], sum)
	a.mcpKeyEnabled = true
	return nil
}

func (a *App) mcpSettings(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "请求方法不支持", 405)
		return
	}
	a.mu.Lock()
	enabled := a.mcpKeyEnabled
	a.mu.Unlock()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = mcpSettingsPage.Execute(w, struct {
		CSRF    string
		Enabled bool
	}{a.csrf, enabled})
}

func (a *App) saveMCPSettings(w http.ResponseWriter, r *http.Request) {
	if err := a.post(r); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	action := r.PostForm.Get("action")
	var hash [32]byte
	var data []byte
	switch action {
	case "save":
		key := r.PostForm.Get("key")
		if len(key) < 32 || len(key) > 256 || strings.TrimSpace(key) != key || strings.ContainsAny(key, " \t\r\n") {
			http.Error(w, "密钥必须为 32 至 256 字节，且不能包含空白字符", 400)
			return
		}
		// Bearer credentials consist of visible ASCII; avoid keys clients cannot send.
		for _, c := range key {
			if c < 0x21 || c > 0x7e {
				http.Error(w, "密钥只能包含 ASCII 可见字符", 400)
				return
			}
		}
		hash = sha256.Sum256([]byte(key))
		data = []byte(hex.EncodeToString(hash[:]))
	case "disable":
		data = []byte{}
	default:
		http.Error(w, "无效操作", 400)
		return
	}
	a.mu.Lock()
	err := writeFile(filepath.Join(a.dir, "mcp-key.sha256"), data)
	if err == nil {
		a.mcpKeyHash = hash
		a.mcpKeyEnabled = action == "save"
	}
	a.mu.Unlock()
	if err != nil {
		http.Error(w, "保存失败", 500)
		return
	}
	http.Redirect(w, r, base+"/mcp/settings", http.StatusSeeOther)
}

var mcpSettingsPage = template.Must(template.New("mcp-settings").Parse(`<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>MCP 接口 · 藏舟</title>` + styles + `</head><body><div class="shell">` + navHeader("mcp/settings") + `<main class="main"><header class="top"><div><div class="eyebrow">MCP ACCESS</div><h1>MCP 接口</h1></div></header><section class="card"><h2 class="card-title">独立访问密钥</h2><p class="sub">{{if .Enabled}}密钥已启用。{{else}}密钥未启用，MCP 接口不可用。{{end}}设置或更换密钥后立即生效；应用只保存密钥的校验值，不能再次查看原密钥。</p><p class="sub">请使用随机生成的高强度密钥，长度为 32 至 256 个 ASCII 可见字符，不含空格。客户端在 Authorization 请求头中使用 Bearer 密钥，并仍需通过飞牛网关管理员认证；写操作还需要 CSRF。</p><form method="post" action="/app/cangzhou/mcp/settings/save"><input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="action" value="save"><label class="label" for="mcp-key">新密钥</label><input class="field" id="mcp-key" name="key" type="password" minlength="32" maxlength="256" autocomplete="new-password" required><div class="actions"><button class="btn">保存密钥</button></div></form>{{if .Enabled}}<form method="post" action="/app/cangzhou/mcp/settings/save"><input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="action" value="disable"><div class="actions"><button class="btn secondary">停用 MCP 密钥</button></div></form>{{end}}<p class="sub">接口地址：/app/cangzhou/mcp。请使用安全连接并妥善保管密钥。</p></section></main></div></body></html>`))
