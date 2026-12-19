package proxydial

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// connectFixture 构造真实 HTTP CONNECT 代理，不解析或修改隧道业务数据。
func connectFixture(t *testing.T, secure bool) (Config, <-chan http.Header) {
	t.Helper()
	seen := make(chan http.Header, 8)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Host != "origin.invalid:443" {
			w.WriteHeader(400)
			return
		}
		if r.Header.Get("Proxy-Authorization") != "Basic dXA6cHJpdmF0ZQ==" {
			w.WriteHeader(407)
			return
		}
		seen <- r.Header.Clone()
		conn, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		rw.WriteString("HTTP/1.1 200 Connection Established\r\n\r\nhello")
		rw.Flush()
		io.Copy(conn, rw)
	}))
	if secure {
		server.StartTLS()
	} else {
		server.Start()
	}
	t.Cleanup(server.Close)
	host, port, _ := net.SplitHostPort(server.Listener.Addr().String())
	n, _ := strconv.Atoi(port)
	cfg := Config{Type: "http", Server: host, Port: n, Username: "up", Password: "private"}
	if secure {
		cfg.Type = "https"
		roots := x509.NewCertPool()
		roots.AddCert(server.Certificate())
		cfg.TLSConfig = &tls.Config{RootCAs: roots}
	}
	return cfg, seen
}

// TestCONNECTTransparency 验证 HTTP/HTTPS 认证、缓冲数据和大流量均透明，标识不会被加入请求。
func TestCONNECTTransparency(t *testing.T) {
	for _, secure := range []bool{false, true} {
		t.Run(strconv.FormatBool(secure), func(t *testing.T) {
			cfg, seen := connectFixture(t, secure)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			conn, err := DialContext(ctx, cfg, "origin.invalid:443")
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			conn.SetDeadline(time.Now().Add(3 * time.Second))
			greeting := make([]byte, 5)
			if _, err = io.ReadFull(conn, greeting); err != nil || string(greeting) != "hello" {
				t.Fatalf("预读数据丢失：%q %v", greeting, err)
			}
			payload := bytes.Repeat([]byte("transparent-payload"), 8192)
			written := make(chan error, 1)
			go func() { _, err := conn.Write(payload); written <- err }()
			received := make([]byte, len(payload))
			if _, err = io.ReadFull(conn, received); err != nil || !bytes.Equal(payload, received) {
				t.Fatalf("隧道数据损坏：%v", err)
			}
			if err = <-written; err != nil {
				t.Fatal(err)
			}
			headers := <-seen
			for _, name := range []string{"Authorization", "Cookie", "X-User", "X-Forwarded-For"} {
				if headers.Get(name) != "" {
					t.Fatalf("额外发送用户标识：%s", name)
				}
			}
		})
	}
}

// TestCONNECTRejectsAuthenticationAndTLS 验证认证或证书错误时不会建立隧道或回退到直连。
func TestCONNECTRejectsAuthenticationAndTLS(t *testing.T) {
	cfg, _ := connectFixture(t, false)
	cfg.Password = "wrong-password"
	conn, err := DialContext(context.Background(), cfg, "origin.invalid:443")
	if conn != nil || err == nil || !strings.Contains(err.Error(), "407") || strings.Contains(err.Error(), cfg.Password) {
		t.Fatalf("认证拒绝处理错误：%v", err)
	}
	secured, _ := connectFixture(t, true)
	secured.TLSConfig = nil
	conn, err = DialContext(context.Background(), secured, "origin.invalid:443")
	if conn != nil || err == nil {
		t.Fatal("错误地接受了无信任 HTTPS 代理证书")
	}
}

// TestCONNECTCancellation 验证等待代理响应时能快速取消，并关闭已建立的 TCP 连接。
func TestCONNECTCancellation(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	closed := make(chan struct{})
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		io.Copy(io.Discard, conn)
		close(closed)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	started := time.Now()
	conn, err := DialContext(ctx, Config{Type: "http", Server: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port}, "origin.invalid:443")
	if err == nil || conn != nil || time.Since(started) > time.Second {
		t.Fatalf("取消失败：%v", err)
	}
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("取消后未关闭连接")
	}
}
