package userrouter

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"gopkg.in/yaml.v3"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// StartRoutingControl 在配置旁创建仅同一系统用户可访问的 Unix socket，不开放新 TCP 端口。
func (c *Client) StartRoutingControl(path string, isJSON bool) (io.Closer, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	socket := absolute + ".routing.sock"
	if info, err := os.Lstat(socket); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("routing control path is not a socket")
		}
		connection, err := net.DialTimeout("unix", socket, 200*time.Millisecond)
		if err == nil {
			connection.Close()
			return nil, fmt.Errorf("routing control socket is already in use")
		}
		if err = os.Remove(socket); err != nil {
			return nil, err
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		return nil, err
	}
	if err = os.Chmod(socket, 0600); err != nil {
		listener.Close()
		return nil, err
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != "POST" || r.URL.Path != "/reload" {
			http.Error(w, "not found", 404)
			return
		}
		var request struct {
			// Digest 绑定管理端刚写入的完整配置，防止应用意外的并发替换文件。
			Digest string `json:"config_sha256"`
			// UserHash 指定需要立即终止旧连接的当前用户认证身份。
			UserHash string `json:"user_hash"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&request) != nil || decoder.Decode(new(interface{})) != io.EOF || len(request.Digest) != 64 {
			http.Error(w, "invalid reload request", 400)
			return
		}
		file, err := os.Open(absolute)
		if err != nil {
			http.Error(w, "cannot read routing config", 500)
			return
		}
		data, err := io.ReadAll(io.LimitReader(file, 32<<20))
		file.Close()
		if err != nil {
			http.Error(w, "cannot read routing config", 500)
			return
		}
		digest := sha256.Sum256(data)
		if request.Digest != hex.EncodeToString(digest[:]) {
			http.Error(w, "routing config changed; retry", 409)
			return
		}
		var cfg Config
		if isJSON {
			err = json.Unmarshal(data, &cfg)
		} else {
			err = yaml.Unmarshal(data, &cfg)
		}
		if err != nil {
			http.Error(w, "invalid routing config; existing routes unchanged", 422)
			return
		}
		if err = c.ReloadUser(&cfg, request.UserHash); err != nil {
			http.Error(w, "invalid routing policy; existing routes unchanged", 422)
			return
		}
		io.WriteString(w, `{"ok":true}`)
	})
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second}
	go server.Serve(listener)
	go func() { <-c.rootCtx.Done(); server.Close() }()
	return server, nil
}
