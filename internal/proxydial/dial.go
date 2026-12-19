// Package proxydial 通过明确的上游协议建立 TCP 隧道，不修改隧道内的请求内容。
package proxydial

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"golang.org/x/net/proxy"
)

// Config 只保存上游连接参数，不包含应用用户标识。
type Config struct {
	// Type 是 socks5、http 或 https，https 表示到代理本身使用 TLS。
	Type string
	// Server 是代理主机。
	Server string
	// Port 是代理端口。
	Port int
	// Username 是上游认证用户名。
	Username string
	// Password 只发给上游代理，不加入目标请求。
	Password string
	// TLSConfig 可由调用方配置代理证书信任，默认使用系统根证书。
	TLSConfig *tls.Config
}

// bufferedConn 保留 CONNECT 响应后可能提前读入的隧道数据。
type bufferedConn struct {
	// Conn 提供连接的关闭、地址和超时方法。
	net.Conn
	// reader 保留握手缓冲区。
	reader *bufio.Reader
}

// Read 优先返回握手阶段已读入的业务数据。
func (c *bufferedConn) Read(p []byte) (int, error) { return c.reader.Read(p) }

// headerReader 仅在解析代理响应头时限制读取大小，隧道建立后解除限制。
type headerReader struct {
	// conn 是实际连接。
	conn net.Conn
	// remaining 为负时表示已经进入透明隧道阶段。
	remaining int
}

// Read 在握手阶段拒绝超大响应头，不限制后续业务流量。
func (r *headerReader) Read(p []byte) (int, error) {
	if r.remaining == 0 {
		return 0, fmt.Errorf("proxy response headers exceed limit")
	}
	if r.remaining > 0 && len(p) > r.remaining {
		p = p[:r.remaining]
	}
	n, err := r.conn.Read(p)
	if r.remaining > 0 {
		r.remaining -= n
	}
	return n, err
}

// DialContext 完成 SOCKS5 或 HTTP CONNECT；HTTPS 代理严格验证证书及主机名。
func DialContext(ctx context.Context, cfg Config, address string) (net.Conn, error) {
	endpoint := net.JoinHostPort(cfg.Server, strconv.Itoa(cfg.Port))
	if cfg.Type == "socks5" {
		var auth *proxy.Auth
		if cfg.Username != "" {
			auth = &proxy.Auth{User: cfg.Username, Password: cfg.Password}
		}
		dialer, err := proxy.SOCKS5("tcp", endpoint, auth, &net.Dialer{Timeout: 5 * time.Second})
		if err != nil {
			return nil, fmt.Errorf("invalid SOCKS5 proxy")
		}
		return dialer.(proxy.ContextDialer).DialContext(ctx, "tcp", address)
	}
	if cfg.Type != "http" && cfg.Type != "https" {
		return nil, fmt.Errorf("unsupported proxy protocol")
	}

	// 有界握手同时响应请求取消，成功后停止取消监听，避免关闭已交给业务层的连接。
	handshake, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(handshake, "tcp", endpoint)
	if err != nil {
		return nil, fmt.Errorf("proxy TCP connection failed: %w", err)
	}
	raw := conn
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		select {
		case <-handshake.Done():
			raw.Close()
		case <-stop:
		}
	}()
	defer func() { close(stop); <-stopped }()
	success := false
	defer func() {
		if !success {
			raw.Close()
		}
	}()
	deadline, _ := handshake.Deadline()
	conn.SetDeadline(deadline)
	if cfg.Type == "https" {
		settings := &tls.Config{MinVersion: tls.VersionTLS12}
		if cfg.TLSConfig != nil {
			settings = cfg.TLSConfig.Clone()
		}
		settings.ServerName = cfg.Server
		secured := tls.Client(conn, settings)
		if err := secured.HandshakeContext(handshake); err != nil {
			return nil, fmt.Errorf("proxy TLS validation failed: %w", err)
		}
		conn = secured
	}

	// CONNECT 仅向代理提交目标和上游认证，业务请求通过建立的字节流原样传输。
	request := &http.Request{Method: http.MethodConnect, URL: &url.URL{Opaque: address}, Host: address, Header: make(http.Header)}
	if cfg.Username != "" {
		request.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(cfg.Username+":"+cfg.Password)))
	}
	if err := request.Write(conn); err != nil {
		return nil, fmt.Errorf("proxy CONNECT write failed")
	}
	limited := &headerReader{conn: conn, remaining: 32 << 10}
	reader := bufio.NewReader(limited)
	response, err := http.ReadResponse(reader, request)
	if err != nil {
		return nil, fmt.Errorf("invalid proxy CONNECT response")
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("proxy CONNECT returned HTTP %d", response.StatusCode)
	}
	if err := handshake.Err(); err != nil {
		return nil, err
	}
	limited.remaining = -1
	conn.SetDeadline(time.Time{})
	success = true
	return &bufferedConn{Conn: conn, reader: reader}, nil
}
