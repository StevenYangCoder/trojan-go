package proxy

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/p4gefau1t/trojan-go/config"
	"github.com/p4gefau1t/trojan-go/statistic"
	"github.com/p4gefau1t/trojan-go/statistic/memory"
	"github.com/p4gefau1t/trojan-go/tunnel"
)

// lifecycleAuth 记录认证器是否在收发回调结束之后关闭。
type lifecycleAuth struct {
	// Authenticator 提供现有内存认证接口。
	statistic.Authenticator
	// closed 记录 Close 调用次数。
	closed int32
}

// Close 标记最终刷新已经发生。
func (a *lifecycleAuth) Close() error { atomic.AddInt32(&a.closed, 1); return nil }

// idleTunnel 在代理取消时退出接受循环，不访问网络。
type idleTunnel struct {
	// ctx 表示所属代理的生命周期。
	ctx context.Context
	// entered 用于同步两个接受循环已启动。
	entered chan struct{}
}

// AcceptConn 模拟空闲流连接监听。
func (s *idleTunnel) AcceptConn(tunnel.Tunnel) (tunnel.Conn, error) {
	s.entered <- struct{}{}
	<-s.ctx.Done()
	return nil, s.ctx.Err()
}

// AcceptPacket 模拟空闲数据报监听。
func (s *idleTunnel) AcceptPacket(tunnel.Tunnel) (tunnel.PacketConn, error) {
	s.entered <- struct{}{}
	<-s.ctx.Done()
	return nil, s.ctx.Err()
}

// DialConn 不会在空闲代理中被调用。
func (s *idleTunnel) DialConn(*tunnel.Address, tunnel.Tunnel) (tunnel.Conn, error) {
	return nil, fmt.Errorf("unused")
}

// DialPacket 不会在空闲代理中被调用。
func (s *idleTunnel) DialPacket(tunnel.Tunnel) (tunnel.PacketConn, error) {
	return nil, fmt.Errorf("unused")
}

// Close 的取消由代理上下文负责。
func (s *idleTunnel) Close() error { return nil }

// TestCloseWaitsAndScopesAuthenticators 验证关闭等待尾部计数且不误关另一代理的认证器。
func TestCloseWaitsAndScopesAuthenticators(t *testing.T) {
	statistic.RegisterAuthenticatorCreator("LIFECYCLE_TEST", func(ctx context.Context) (statistic.Authenticator, error) {
		mem, err := memory.NewAuthenticator(ctx)
		return &lifecycleAuth{Authenticator: mem}, err
	})
	create := func(id string) (*Proxy, *lifecycleAuth) {
		ctx := config.WithConfig(context.WithValue(context.Background(), Name+"_ID", id), memory.Name, &memory.Config{})
		ctx, cancel := context.WithCancel(ctx)
		auth, err := statistic.NewAuthenticator(ctx, "LIFECYCLE_TEST")
		if err != nil {
			t.Fatal(err)
		}
		server := &idleTunnel{ctx: ctx, entered: make(chan struct{}, 2)}
		p := NewProxy(ctx, cancel, []tunnel.Server{server}, server)
		go p.Run()
		for i := 0; i < 2; i++ {
			select {
			case <-server.entered:
			case <-time.After(time.Second):
				t.Fatal("代理未启动")
			}
		}
		return p, auth.(*lifecycleAuth)
	}
	first, a := create("minute-lifecycle-first")
	second, b := create("minute-lifecycle-second")
	defer second.Close()
	first.relays.Add(1)
	closed := make(chan struct{})
	go func() { first.Close(); close(closed) }()
	select {
	case <-first.ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("关闭未取消连接")
	}
	if atomic.LoadInt32(&a.closed) != 0 {
		t.Fatal("收发未完成就关闭数据库")
	}
	first.relays.Done()
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("关闭未等待尾部刷新")
	}
	if atomic.LoadInt32(&a.closed) != 1 || atomic.LoadInt32(&b.closed) != 0 {
		t.Fatal("关闭了错误的认证器")
	}
	first.Close()
	if atomic.LoadInt32(&a.closed) != 1 {
		t.Fatal("重复关闭认证器")
	}
	if err := first.Run(); err != nil {
		t.Fatal(err)
	}
}
