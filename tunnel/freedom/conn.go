package freedom

import (
	"bytes"
	"context"
	"io"
	"net"
	"sync"

	"github.com/p4gefau1t/trojan-go/common"
	"github.com/p4gefau1t/trojan-go/log"
	"github.com/p4gefau1t/trojan-go/tunnel"
)

const MaxPacketSize = 1024 * 8

type Conn struct {
	net.Conn
}

func (c *Conn) Metadata() *tunnel.Metadata {
	return nil
}

type PacketConn struct {
	*net.UDPConn
}

func (c *PacketConn) WriteWithMetadata(p []byte, m *tunnel.Metadata) (int, error) {
	return c.WriteTo(p, m.Address)
}

func (c *PacketConn) ReadWithMetadata(p []byte) (int, *tunnel.Metadata, error) {
	n, addr, err := c.ReadFrom(p)
	if err != nil {
		return 0, nil, err
	}
	address, err := tunnel.NewAddressFromAddr("udp", addr.String())
	common.Must(err)
	metadata := &tunnel.Metadata{
		Address: address,
	}
	return n, metadata, nil
}

func (c *PacketConn) WriteTo(p []byte, addr net.Addr) (int, error) {
	if udpAddr, ok := addr.(*net.UDPAddr); ok {
		return c.WriteToUDP(p, udpAddr)
	}
	ip, err := addr.(*tunnel.Address).ResolveIP()
	if err != nil {
		return 0, err
	}
	udpAddr := &net.UDPAddr{
		IP:   ip,
		Port: addr.(*tunnel.Address).Port,
	}
	return c.WriteToUDP(p, udpAddr)
}

// SocksPacketConn 管理一个 SOCKS5 UDP 关联及其 TCP 控制连接。
type SocksPacketConn struct {
	// PacketConn 是用于交换封装数据报的本地 socket。
	net.PacketConn
	// socksAddr 是代理返回的 UDP 中继地址。
	socksAddr *net.UDPAddr
	// control 维持 UDP ASSOCIATE 的生命周期。
	control net.Conn
	// cancel 结束关联的后台关闭监听。
	cancel context.CancelFunc
	// closeOnce 避免多个退出路径重复关闭关联。
	closeOnce sync.Once
}

// WriteWithMetadata 只序列化目标地址和原始业务数据，不发送内部用户标识。
func (c *SocksPacketConn) WriteWithMetadata(payload []byte, metadata *tunnel.Metadata) (int, error) {
	buf := bytes.NewBuffer(make([]byte, 0, MaxPacketSize))
	buf.Write([]byte{0, 0, 0}) // RSV, FRAG
	common.Must(metadata.Address.WriteTo(buf))
	buf.Write(payload)
	_, err := c.PacketConn.WriteTo(buf.Bytes(), c.socksAddr)
	if err != nil {
		return 0, err
	}
	log.Debug("sent udp packet to " + c.socksAddr.String() + " with metadata " + metadata.String())
	return len(payload), nil
}

// ReadWithMetadata 验证中继来源和完整包头，忽略不支持的分片数据报。
func (c *SocksPacketConn) ReadWithMetadata(payload []byte) (int, *tunnel.Metadata, error) {
	buf := make([]byte, MaxPacketSize+262)
	for {
		n, from, err := c.PacketConn.ReadFrom(buf)
		if err != nil {
			return 0, nil, err
		}
		if from.String() != c.socksAddr.String() || n < 4 || buf[0] != 0 || buf[1] != 0 || buf[2] != 0 {
			continue
		}
		addr := &tunnel.Address{NetworkType: "udp"}
		r := bytes.NewBuffer(buf[3:n])
		if err := addr.ReadFrom(r); err != nil {
			continue
		}
		metadata := &tunnel.Metadata{Address: addr}
		if r.Len() > len(payload) {
			return copy(payload, r.Bytes()), metadata, io.ErrShortBuffer
		}
		return copy(payload, r.Bytes()), metadata, nil
	}
}

// Close 同时关闭控制连接和数据 socket，唤醒阻塞读取。
func (c *SocksPacketConn) Close() error {
	var err error
	c.closeOnce.Do(func() {
		c.cancel()
		c.control.Close()
		err = c.PacketConn.Close()
	})
	return err
}
