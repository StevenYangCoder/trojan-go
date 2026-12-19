package userrouter

import (
	"context"
	"fmt"
	"time"

	"github.com/p4gefau1t/trojan-go/internal/proxydial"
	"github.com/p4gefau1t/trojan-go/tunnel"
	"github.com/p4gefau1t/trojan-go/tunnel/freedom"
)

// httpClient 使用 HTTP CONNECT 建立用户独占的上游隧道。
type httpClient struct {
	// ctx 控制握手取消，不在连接中发送用户认证标识。
	ctx context.Context
	// cancel 在快照回收时停止未完成握手。
	cancel context.CancelFunc
	// proxy 保存明确识别后的上游参数。
	proxy ProxyConfig
}

// newHTTPClient 构造轻量出口，实际连接在每个用户请求到达时创建。
func newHTTPClient(ctx context.Context, proxy ProxyConfig) *httpClient {
	ctx, cancel := context.WithCancel(ctx)
	return &httpClient{ctx: ctx, cancel: cancel, proxy: proxy}
}

// DialConn 将目标和上游凭据仅交给代理，隧道内的业务请求保持原样。
func (c *httpClient) DialConn(address *tunnel.Address, _ tunnel.Tunnel) (tunnel.Conn, error) {
	ctx, cancel := context.WithTimeout(c.ctx, 10*time.Second)
	defer cancel()
	p := c.proxy
	conn, err := proxydial.DialContext(ctx, proxydial.Config{Type: p.Type, Server: p.Server, Port: p.Port, Username: p.Username, Password: p.Password}, address.String())
	if err != nil {
		return nil, err
	}
	return &freedom.Conn{Conn: conn}, nil
}

// DialPacket 明确拒绝 HTTP 代理上的 UDP，不降级为直连。
func (c *httpClient) DialPacket(tunnel.Tunnel) (tunnel.PacketConn, error) {
	return nil, fmt.Errorf("HTTP CONNECT does not support UDP")
}

// Close 取消当前快照上未完成的握手，已建立会话由用户路由层按身份关闭。
func (c *httpClient) Close() error { c.cancel(); return nil }
