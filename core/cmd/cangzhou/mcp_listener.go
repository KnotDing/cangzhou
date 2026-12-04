package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type mcpListenerConfig struct {
	Enabled bool   `json:"enabled"`
	Host    string `json:"host"`
	Port    int    `json:"port"`
}

func defaultMCPListenerConfig() mcpListenerConfig {
	return mcpListenerConfig{Host: "127.0.0.1", Port: 8341}
}
func (c mcpListenerConfig) address() (string, error) {
	ip := net.ParseIP(c.Host)
	if ip == nil || strings.Contains(c.Host, "%") {
		return "", errors.New("监听地址必须是 IP 地址")
	}
	if c.Port < 1024 || c.Port > 65535 {
		return "", errors.New("端口必须在 1024 至 65535 之间")
	}
	return net.JoinHostPort(ip.String(), strconv.Itoa(c.Port)), nil
}

func (a *App) loadMCPListener() error {
	a.mcpListenMu.Lock()
	defer a.mcpListenMu.Unlock()
	a.mcpListenConfig = defaultMCPListenerConfig()
	b, err := os.ReadFile(filepath.Join(a.dir, "mcp-listener.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		a.mcpListenError = "读取监听设置失败"
		return err
	}
	var cfg mcpListenerConfig
	if err = json.Unmarshal(b, &cfg); err != nil {
		a.mcpListenError = "监听设置无效"
		return err
	}
	if _, err = cfg.address(); err != nil {
		a.mcpListenError = "监听设置无效"
		return err
	}
	a.mcpListenConfig = cfg
	if !cfg.Enabled {
		return nil
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port)))
	if err != nil {
		a.mcpListenError = "无法启动监听，请检查地址和端口"
		return err
	}
	a.mcpListener = ln
	a.mcpServer = a.serveMCPListener(ln)
	return nil
}

func (a *App) serveMCPListener(ln net.Listener) *http.Server {
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		securityHeaders(w)
		if r.URL.Path != "/mcp" {
			http.NotFound(w, r)
			return
		}
		a.serveMCP(w, r, false)
	})}
	go func() {
		err := srv.Serve(ln)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			a.mcpListenMu.Lock()
			if a.mcpServer == srv {
				a.mcpServer = nil
				a.mcpListenError = "MCP 监听已停止"
			}
			a.mcpListenMu.Unlock()
		}
	}()
	return srv
}

func closeMCPServer(srv *http.Server) {
	if srv == nil {
		return
	}
	// Shutdown immediately closes the listening socket and idle connections; an
	// operation already in progress is allowed to complete.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
}

func (a *App) stopMCPListener() {
	a.mcpListenMu.Lock()
	old := a.mcpServer
	listener := a.mcpListener
	a.mcpServer = nil
	a.mcpListener = nil
	if listener != nil {
		_ = listener.Close()
	}
	a.mcpListenMu.Unlock()
	closeMCPServer(old)
}

func (a *App) updateMCPListener(cfg mcpListenerConfig) error {
	addr, err := cfg.address()
	if err != nil {
		return err
	}
	a.mcpListenMu.Lock()
	defer a.mcpListenMu.Unlock()
	var ln net.Listener
	same := cfg.Enabled && a.mcpServer != nil && cfg.Host == a.mcpListenConfig.Host && cfg.Port == a.mcpListenConfig.Port
	if cfg.Enabled && !same {
		a.mu.Lock()
		enabled := a.mcpKeyEnabled
		a.mu.Unlock()
		if !enabled {
			return errors.New("请先设置 MCP 密钥")
		}
		ln, err = net.Listen("tcp", addr)
		if err != nil {
			return fmt.Errorf("无法监听指定地址和端口: %w", err)
		}
	}
	b, err := json.Marshal(cfg)
	if err == nil {
		err = writeFile(filepath.Join(a.dir, "mcp-listener.json"), b)
	}
	if err != nil {
		if ln != nil {
			_ = ln.Close()
		}
		return errors.New("保存监听设置失败")
	}
	old := a.mcpServer
	oldListener := a.mcpListener
	a.mcpListenConfig = cfg
	a.mcpListenError = ""
	if !same {
		a.mcpServer = nil
		a.mcpListener = ln
		if oldListener != nil {
			_ = oldListener.Close()
		}
		if ln != nil {
			a.mcpServer = a.serveMCPListener(ln)
		}
		if old != nil {
			go closeMCPServer(old)
		}
	}
	return nil
}

func (a *App) saveMCPListener(w http.ResponseWriter, r *http.Request) {
	if err := a.post(r); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	port, err := strconv.Atoi(r.PostForm.Get("port"))
	if err != nil {
		http.Error(w, "无效端口", 400)
		return
	}
	cfg := mcpListenerConfig{Enabled: r.PostForm.Get("enabled") == "yes", Host: strings.TrimSpace(r.PostForm.Get("host")), Port: port}
	if err = a.updateMCPListener(cfg); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	http.Redirect(w, r, base+"/mcp/settings", http.StatusSeeOther)
}
