package userrouter

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"time"

	"github.com/p4gefau1t/trojan-go/tunnel"
)

// packetResult 传递某个 UDP 出口返回的数据或错误。
type packetResult struct {
	// payload 保存独立的数据报缓冲。
	payload []byte
	// metadata 保存响应来源，不包含任何线上新增用户字段。
	metadata *tunnel.Metadata
	// err 保存出口读取错误。
	err error
}

// packetConn 将一个用户的 UDP 会话按目的地址分发到多个出口。
type packetConn struct {
	// release 在 UDP 会话结束时释放持有的快照。
	release func(*packetConn)
	// bind 将活动 UDP 会话登记到认证用户，用于精确终止该用户的旧会话。
	bind func(*packetConn, string) error
	// client 提供只读用户策略。
	client *Client
	// ctx 控制所有出口读取协程。
	ctx context.Context
	// cancel 结束本 UDP 会话。
	cancel context.CancelFunc
	// mu 保护出口缓存、身份和截止时间。
	mu sync.Mutex
	// closed 标记会话已经关闭。
	closed bool
	// userHash 固定首个数据报的可信用户，阻止会话跨用户复用。
	userHash string
	// conns 按出口复用 UDP 关联，避免每个数据报重新握手。
	conns map[*outbound]tunnel.PacketConn
	// routes 固定同一目标的出口，避免 DNS 变化造成会话中途切换。
	routes map[string]*outbound
	// results 汇总所有出口的响应。
	results chan packetResult
	// readDeadline 控制聚合读取等待时间。
	readDeadline time.Time
	// writeDeadline 应用到所有已有和新增出口。
	writeDeadline time.Time
	// deadlineChanged 唤醒正在等待响应的读取者。
	deadlineChanged chan struct{}
}

// newPacketConn 创建尚未建立实际出口的 UDP 会话。
func newPacketConn(client *Client) *packetConn { return newManagedPacketConn(client, nil, nil) }

// newManagedPacketConn 在启动会话清理协程前绑定租约回调和用户登记函数。
func newManagedPacketConn(client *Client, release func(*packetConn), bind func(*packetConn, string) error) *packetConn {
	ctx, cancel := context.WithCancel(client.ctx)
	p := &packetConn{
		client: client, ctx: ctx, cancel: cancel,
		conns:   make(map[*outbound]tunnel.PacketConn),
		routes:  make(map[string]*outbound),
		results: make(chan packetResult, 32), deadlineChanged: make(chan struct{}),
	}
	p.release = release
	p.bind = bind
	go func() {
		<-ctx.Done()
		p.Close()
	}()
	return p
}

// connection 延迟建立并缓存出口；并发重复建立的关联会立即关闭。
func (p *packetConn) connection(out *outbound) (tunnel.PacketConn, error) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, net.ErrClosed
	}
	conn := p.conns[out]
	p.mu.Unlock()
	if conn != nil {
		return conn, nil
	}
	conn, err := out.client.DialPacket(nil)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		conn.Close()
		return nil, net.ErrClosed
	}
	if existing := p.conns[out]; existing != nil {
		conn.Close()
		return existing, nil
	}
	if err := conn.SetWriteDeadline(p.writeDeadline); err != nil {
		conn.Close()
		return nil, err
	}
	p.conns[out] = conn
	go p.readLoop(conn)
	return conn, nil
}

// readLoop 汇总单个出口响应，关闭时由底层 socket 唤醒并退出。
func (p *packetConn) readLoop(conn tunnel.PacketConn) {
	for {
		buf := make([]byte, 8192)
		n, metadata, err := conn.ReadWithMetadata(buf)
		select {
		case p.results <- packetResult{payload: buf[:n], metadata: metadata, err: err}:
		case <-p.ctx.Done():
			return
		}
		if err != nil {
			return
		}
	}
}

// WriteWithMetadata 固定认证身份并按目标选路，拒绝规则仅丢弃当前数据报。
func (p *packetConn) WriteWithMetadata(payload []byte, metadata *tunnel.Metadata) (int, error) {
	if metadata == nil || metadata.Address == nil || metadata.UserHash == "" {
		return 0, fmt.Errorf("UDP user routing requires authenticated metadata")
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return 0, net.ErrClosed
	}
	if p.userHash != "" && p.userHash != metadata.UserHash {
		p.mu.Unlock()
		return 0, fmt.Errorf("UDP association cannot switch authenticated user")
	}
	p.userHash = metadata.UserHash
	key := fmt.Sprintf("%d/%s", metadata.Address.AddressType, metadata.Address.String())
	out := p.routes[key]
	p.mu.Unlock()
	if p.bind != nil {
		if err := p.bind(p, metadata.UserHash); err != nil {
			p.Close()
			return 0, err
		}
	}

	if out == nil {
		selected, err := p.client.selectOutbound(metadata, "udp")
		if errors.Is(err, errRejected) {
			return len(payload), nil
		}
		if err != nil {
			return 0, err
		}
		p.mu.Lock()
		out = p.routes[key]
		if out == nil {
			out = selected
			p.routes[key] = out
		}
		p.mu.Unlock()
	}
	conn, err := p.connection(out)
	if err != nil {
		return 0, err
	}
	// 只把目标地址交给出口，确保认证标识不会进入上游序列化逻辑。
	return conn.WriteWithMetadata(payload, &tunnel.Metadata{Address: metadata.Address})
}

// ReadWithMetadata 返回任意出口的响应，并支持动态修改读取截止时间。
func (p *packetConn) ReadWithMetadata(payload []byte) (int, *tunnel.Metadata, error) {
	for {
		p.mu.Lock()
		deadline, changed, closed := p.readDeadline, p.deadlineChanged, p.closed
		p.mu.Unlock()
		if closed {
			return 0, nil, net.ErrClosed
		}
		var timer *time.Timer
		var timeout <-chan time.Time
		if !deadline.IsZero() {
			if !time.Now().Before(deadline) {
				return 0, nil, os.ErrDeadlineExceeded
			}
			timer = time.NewTimer(time.Until(deadline))
			timeout = timer.C
		}
		select {
		case result := <-p.results:
			if timer != nil {
				timer.Stop()
			}
			n := copy(payload, result.payload)
			if n < len(result.payload) && result.err == nil {
				result.err = io.ErrShortBuffer
			}
			return n, result.metadata, result.err
		case <-timeout:
			return 0, nil, os.ErrDeadlineExceeded
		case <-changed:
		case <-p.ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			return 0, nil, net.ErrClosed
		}
		if timer != nil {
			timer.Stop()
		}
	}
}

// ReadFrom 以标准数据报接口返回响应来源。
func (p *packetConn) ReadFrom(payload []byte) (int, net.Addr, error) {
	n, metadata, err := p.ReadWithMetadata(payload)
	if metadata == nil {
		return n, nil, err
	}
	return n, metadata.Address, err
}

// WriteTo 在身份已经固定的会话内发送指定目标的数据报。
func (p *packetConn) WriteTo(payload []byte, addr net.Addr) (int, error) {
	address, err := tunnel.NewAddressFromAddr("udp", addr.String())
	if err != nil {
		return 0, err
	}
	p.mu.Lock()
	hash := p.userHash
	p.mu.Unlock()
	return p.WriteWithMetadata(payload, &tunnel.Metadata{Address: address, UserHash: hash})
}

// LocalAddr 返回虚拟聚合会话的本地地址，实际 socket 地址属于各出口。
func (p *packetConn) LocalAddr() net.Addr {
	return &net.UDPAddr{}
}

// SetReadDeadline 更新读取截止时间并唤醒所有等待者。
func (p *packetConn) SetReadDeadline(deadline time.Time) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return net.ErrClosed
	}
	p.readDeadline = deadline
	close(p.deadlineChanged)
	p.deadlineChanged = make(chan struct{})
	return nil
}

// SetWriteDeadline 更新所有出口及后续新增出口的写入截止时间。
func (p *packetConn) SetWriteDeadline(deadline time.Time) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return net.ErrClosed
	}
	p.writeDeadline = deadline
	for _, conn := range p.conns {
		if err := conn.SetWriteDeadline(deadline); err != nil {
			return err
		}
	}
	return nil
}

// SetDeadline 同时更新读取和写入截止时间。
func (p *packetConn) SetDeadline(deadline time.Time) error {
	if err := p.SetReadDeadline(deadline); err != nil {
		return err
	}
	return p.SetWriteDeadline(deadline)
}

// Close 幂等关闭所有已建立的 UDP 关联并停止后台读取。
func (p *packetConn) Close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	conns := make([]tunnel.PacketConn, 0, len(p.conns))
	for _, conn := range p.conns {
		conns = append(conns, conn)
	}
	p.mu.Unlock()
	p.cancel()
	for _, conn := range conns {
		conn.Close()
	}
	if p.release != nil {
		p.release(p)
	}
	return nil
}
