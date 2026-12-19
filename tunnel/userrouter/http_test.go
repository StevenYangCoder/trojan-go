package userrouter

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/p4gefau1t/trojan-go/common"
	"github.com/p4gefau1t/trojan-go/tunnel"
)

// TestHTTPOutboundIsolationAndReload 验证实际用户路由经过 CONNECT、身份不泄露且热更新只关闭目标用户。
func TestHTTPOutboundIsolationAndReload(t *testing.T) {
	seen := make(chan http.Header, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "CONNECT" || r.Host != "origin.invalid:443" || r.Header.Get("Proxy-Authorization") != "Basic dXA6cHJpdmF0ZQ==" {
			w.WriteHeader(407)
			return
		}
		seen <- r.Header.Clone()
		conn, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		rw.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n")
		rw.Flush()
		io.Copy(conn, rw)
	}))
	defer server.Close()
	node := ProxyConfig{Name: "exit", Type: "http", Server: "127.0.0.1", Port: server.Listener.Addr().(*net.TCPAddr).Port, Username: "up", Password: "private"}
	users := map[string]UserConfig{"alice": {Password: "alice", Proxies: []ProxyConfig{node}, Rules: []string{"MATCH,exit"}}, "bob": {Password: "bob", Proxies: []ProxyConfig{node}, Rules: []string{"MATCH,exit"}}}
	client := reloadClient(t, users)
	address := tunnel.NewAddressFromHostPort("tcp", "origin.invalid", 443)
	alice, err := client.DialConnWithMetadata(&tunnel.Metadata{UserHash: common.SHA224String("alice"), Address: address})
	if err != nil {
		t.Fatal(err)
	}
	defer alice.Close()
	bob, err := client.DialConnWithMetadata(&tunnel.Metadata{UserHash: common.SHA224String("bob"), Address: address})
	if err != nil {
		t.Fatal(err)
	}
	defer bob.Close()
	for i := 0; i < 2; i++ {
		headers := <-seen
		if headers.Get("X-User") != "" || headers.Get("Authorization") != "" || strings.Contains(headers.Get("Proxy-Authorization"), common.SHA224String("alice")) {
			t.Fatal("转发了内部认证信息")
		}
	}
	users["alice"] = UserConfig{Password: "alice", Rules: []string{"MATCH,REJECT"}}
	if err = client.ReloadUser(&Config{Users: users}, common.SHA224String("alice")); err != nil {
		t.Fatal(err)
	}
	if _, err = alice.Write([]byte("old")); err == nil {
		t.Fatal("没有关闭当前用户旧 CONNECT 会话")
	}
	bob.SetDeadline(time.Now().Add(time.Second))
	if _, err = bob.Write([]byte("alive")); err != nil {
		t.Fatal(err)
	}
	response := make([]byte, 5)
	if _, err = io.ReadFull(bob, response); err != nil || string(response) != "alive" {
		t.Fatalf("影响了其他用户 CONNECT 会话：%v", err)
	}
}
