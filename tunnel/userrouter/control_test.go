package userrouter

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

// TestPrivateRoutingControl 验证真实 Unix 控制接口、配置摘要和失败时原子保留运行策略。
func TestPrivateRoutingControl(t *testing.T) {
	c := reloadClient(t, nil)
	directory, err := os.MkdirTemp("/tmp", "routing-control-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(directory)
	path := filepath.Join(directory, "config.json")
	data := []byte(`{"user_routing":{"alice":{"password":"alice","rules":["MATCH,DIRECT"]}}}`)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	control, err := c.StartRoutingControl(path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer control.Close()
	info, err := os.Stat(path + ".routing.sock")
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("控制接口权限错误", err)
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path+".routing.sock")
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}
	request := func(digest string) int {
		body, _ := json.Marshal(map[string]string{"config_sha256": digest})
		response, err := client.Post("http://routing/reload", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		io.Copy(io.Discard, response.Body)
		return response.StatusCode
	}
	digest := sha256.Sum256(data)
	if code := request(hex.EncodeToString(digest[:])); code != 200 {
		t.Fatalf("热更新失败 HTTP %d", code)
	}
	c.mu.Lock()
	snapshot := c.active
	c.mu.Unlock()
	if len(snapshot.users) != 1 {
		t.Fatal("更新配置未应用")
	}
	if code := request("0000000000000000000000000000000000000000000000000000000000000000"); code != 409 || c.active != snapshot {
		t.Fatal("摘要不匹配仍然修改了运行配置")
	}
	invalid := []byte(`{"user_routing":{"alice":{"hash":"bad","rules":["MATCH,DIRECT"]}}}`)
	if err := os.WriteFile(path, invalid, 0600); err != nil {
		t.Fatal(err)
	}
	digest = sha256.Sum256(invalid)
	if code := request(hex.EncodeToString(digest[:])); code != 422 || c.active != snapshot {
		t.Fatal("无效规则影响旧快照")
	}
}
