package freedom

import (
	"context"
	"fmt"
	"io"
	"net"
	"time"

	"github.com/txthinking/socks5"

	"github.com/p4gefau1t/trojan-go/tunnel"
)

// dialSocksPacket 为远程 SOCKS5 落地建立可取消的 UDP 关联。
func (c *Client) dialSocksPacket() (tunnel.PacketConn, error) {
	ctx, cancel := context.WithCancel(c.ctx)
	control, err := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", c.proxyAddr.String())
	if err != nil {
		cancel()
		return nil, fmt.Errorf("connect SOCKS5 UDP control: %w", err)
	}
	success := false
	defer func() {
		if !success {
			cancel()
			control.Close()
		}
	}()
	// 握手期间的取消也必须唤醒底层读取；成功后由关联接管控制连接。
	handshakeDone := make(chan struct{})
	defer close(handshakeDone)
	go func() {
		select {
		case <-ctx.Done():
			control.Close()
		case <-handshakeDone:
		}
	}()
	if err := control.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return nil, err
	}
	relay, err := c.negotiateUDP(control)
	if err != nil {
		return nil, fmt.Errorf("negotiate SOCKS5 UDP: %w", err)
	}
	if err := control.SetDeadline(time.Time{}); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// 使用与代理同一地址族的通配地址，避免将远程中继绑定到本机回环接口。
	network, local := "udp4", "0.0.0.0:0"
	if relay.IP.To4() == nil {
		network, local = "udp6", "[::]:0"
	}
	socket, err := net.ListenPacket(network, local)
	if err != nil {
		return nil, err
	}
	packet := &SocksPacketConn{PacketConn: socket, socksAddr: relay, control: control, cancel: cancel}
	success = true
	go func() {
		<-ctx.Done()
		packet.Close()
	}()
	go func() {
		io.Copy(io.Discard, control)
		packet.Close()
	}()
	return packet, nil
}

// negotiateUDP 复用现有 SOCKS5 编解码完成认证和 UDP ASSOCIATE。
func (c *Client) negotiateUDP(control net.Conn) (*net.UDPAddr, error) {
	method := byte(socks5.MethodNone)
	if c.username != "" {
		method = socks5.MethodUsernamePassword
	}
	if _, err := socks5.NewNegotiationRequest([]byte{method}).WriteTo(control); err != nil {
		return nil, err
	}
	negotiation, err := socks5.NewNegotiationReplyFrom(control)
	if err != nil {
		return nil, err
	}
	if negotiation.Ver != 5 || negotiation.Method != method {
		return nil, fmt.Errorf("SOCKS5 authentication method rejected")
	}
	if method == socks5.MethodUsernamePassword {
		if len(c.username) > 255 || len(c.password) > 255 {
			return nil, fmt.Errorf("SOCKS5 credentials exceed 255 bytes")
		}
		if _, err := socks5.NewUserPassNegotiationRequest([]byte(c.username), []byte(c.password)).WriteTo(control); err != nil {
			return nil, err
		}
		auth, err := socks5.NewUserPassNegotiationReplyFrom(control)
		if err != nil {
			return nil, err
		}
		if auth.Ver != 1 || auth.Status != socks5.UserPassStatusSuccess {
			return nil, fmt.Errorf("SOCKS5 credentials rejected")
		}
	}

	// 零地址表示本机尚未公布 UDP 端点，由首次数据报确定实际来源。
	request := socks5.NewRequest(socks5.CmdUDP, socks5.ATYPIPv4, []byte{0, 0, 0, 0}, []byte{0, 0})
	if _, err := request.WriteTo(control); err != nil {
		return nil, err
	}
	reply, err := socks5.NewReplyFrom(control)
	if err != nil {
		return nil, err
	}
	if reply.Ver != 5 || reply.Rep != socks5.RepSuccess {
		return nil, fmt.Errorf("SOCKS5 UDP ASSOCIATE rejected")
	}
	relay, err := net.ResolveUDPAddr("udp", reply.Address())
	if err != nil {
		return nil, err
	}
	if relay.IP.IsUnspecified() {
		relay.IP = control.RemoteAddr().(*net.TCPAddr).IP
	}
	if relay.Port == 0 {
		return nil, fmt.Errorf("SOCKS5 relay returned an invalid port")
	}
	return relay, nil
}
