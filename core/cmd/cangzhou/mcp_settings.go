package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"html/template"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

type mcpPendingKey struct {
	value   string
	expires time.Time
}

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
	var displayedKey string
	userID := r.Header.Get("X-Trim-Userid")
	if pending := a.mcpPendingKeys[userID]; pending != nil {
		delete(a.mcpPendingKeys, userID)
		if time.Now().Before(pending.expires) {
			displayedKey = pending.value
		}
		pending.value = ""
	}
	a.mu.Unlock()
	a.mcpListenMu.Lock()
	cfg, running, listenErr := a.mcpListenConfig, a.mcpServer != nil, a.mcpListenError
	a.mcpListenMu.Unlock()
	if cfg.Host == "" {
		cfg = defaultMCPListenerConfig()
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	_ = mcpSettingsPage.Execute(w, struct {
		CSRF         string
		Enabled      bool
		Listener     mcpListenerConfig
		Running      bool
		ListenError  string
		GeneratedKey string
	}{a.csrf, enabled, cfg, running, listenErr, displayedKey})
}

func (a *App) saveMCPSettings(w http.ResponseWriter, r *http.Request) {
	if err := a.post(r); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	action := r.PostForm.Get("action")
	var hash [32]byte
	var data []byte
	var key string
	switch action {
	case "generate":
		userID := r.Header.Get("X-Trim-Userid")
		if userID == "" {
			http.Error(w, "无效飞牛用户身份", http.StatusForbidden)
			return
		}
		randomBytes := make([]byte, 32)
		if _, err := rand.Read(randomBytes); err != nil {
			http.Error(w, "生成密钥失败", 500)
			return
		}
		key = hex.EncodeToString(randomBytes)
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
		a.mcpKeyEnabled = action == "generate"
		// Rotating or disabling the key invalidates all undisplayed values.
		for _, pending := range a.mcpPendingKeys {
			pending.value = ""
		}
		a.mcpPendingKeys = nil
		if key != "" {
			userID := r.Header.Get("X-Trim-Userid")
			pending := &mcpPendingKey{value: key, expires: time.Now().Add(2 * time.Minute)}
			a.mcpPendingKeys = map[string]*mcpPendingKey{userID: pending}
			time.AfterFunc(2*time.Minute, func() {
				a.mu.Lock()
				if a.mcpPendingKeys[userID] == pending {
					delete(a.mcpPendingKeys, userID)
				}
				a.mu.Unlock()
			})
		}
	}
	a.mu.Unlock()
	if err != nil {
		http.Error(w, "保存失败", 500)
		return
	}
	http.Redirect(w, r, base+"/mcp/settings", http.StatusSeeOther)
}

var mcpSettingsPage = template.Must(template.New("mcp-settings").Parse(`<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>MCP 接口 · 藏舟</title>` + styles + `</head><body><div class="shell">` + navHeader("mcp/settings") + `<main class="main"><header class="top"><div><div class="eyebrow">MCP ACCESS</div><h1>MCP 接口</h1></div></header><section class="card"><h2 class="card-title">独立访问密钥</h2><p class="sub">{{if .Enabled}}密钥已启用。{{else}}密钥未启用，MCP 接口不可用。{{end}}设置或更换密钥后立即生效；应用只保存密钥的校验值，不能再次查看原密钥。</p><p class="sub">密钥由系统随机生成，生成后仅显示一次；如未及时打开页面，2 分钟后将无法查看，可重新生成。独立端口的客户端在 Authorization 请求头中使用 Bearer 密钥，无需飞牛登录或 CSRF。重新生成后，旧密钥立即失效。</p>{{if .GeneratedKey}}<div class="tip warning">密钥仅显示这一次，请立即复制并安全保存；离开或刷新后无法再次查看。</div><label class="label" for="mcp-key">新密钥</label><input class="field" id="mcp-key" type="text" value="{{.GeneratedKey}}" readonly autocomplete="off" spellcheck="false">{{end}}<form method="post" action="/app/cangzhou/mcp/settings/save"><input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="action" value="generate"><div class="actions"><button class="btn">{{if .Enabled}}重新生成密钥{{else}}生成密钥{{end}}</button></div></form>{{if .Enabled}}<form method="post" action="/app/cangzhou/mcp/settings/save"><input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="action" value="disable"><div class="actions"><button class="btn secondary">停用 MCP 密钥</button></div></form>{{end}}</section><section class="card"><h2 class="card-title">独立监听端口</h2><p class="sub">{{if .Running}}监听正在运行。{{else if .Listener.Enabled}}监听未运行。{{else}}监听已关闭。{{end}}{{if .ListenError}} {{.ListenError}}{{end}}</p><p class="sub">默认仅监听本机；需要其他设备访问时填写 NAS 的 IP 地址或 0.0.0.0。只开放 /mcp，访问时需要上面的密钥。</p><div class="tip warning">独立端口使用 HTTP，密钥和数据会明文传输。仅本机或可信网络使用；跨网络访问请通过安全隧道或配置 HTTPS 反向代理，并限制访问来源。</div><form method="post" action="/app/cangzhou/mcp/settings/listener"><input type="hidden" name="csrf" value="{{.CSRF}}"><label class="check"><input type="checkbox" name="enabled" value="yes" {{if .Listener.Enabled}}checked{{end}}>启用独立 MCP 端口</label><label class="label" for="mcp-host">监听 IP 地址</label><input class="field" id="mcp-host" name="host" value="{{.Listener.Host}}" required><label class="label" for="mcp-port">端口</label><input class="field" id="mcp-port" name="port" type="number" min="1024" max="65535" value="{{.Listener.Port}}" required><p class="sub">独立接口路径：/mcp。更改会立即生效；设置密钥后才能启用。</p><div class="actions"><button class="btn">保存监听设置</button></div></form></section></main></div></body></html>`))
