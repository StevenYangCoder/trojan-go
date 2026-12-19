package userrouter

import (
	"context"
	"github.com/p4gefau1t/trojan-go/common"
	"github.com/p4gefau1t/trojan-go/config"
	"github.com/p4gefau1t/trojan-go/tunnel"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// reloadClient 创建带有生命周期清理的可热更新测试实例。
func reloadClient(t *testing.T, users map[string]UserConfig) *Client {
	t.Helper()
	ctx, err := config.WithJSONConfig(context.Background(), []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	instance, err := NewClient(config.WithConfig(ctx, Name, &Config{Users: users}), nil)
	if err != nil {
		t.Fatal(err)
	}
	c := instance.(*Client)
	t.Cleanup(func() { c.Close() })
	return c
}

// reloadEcho 在本机监听并持续回显，便于验证已有连接没有被热更新中断。
func reloadEcho(t *testing.T) net.Listener {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() { defer conn.Close(); io.Copy(conn, conn) }()
		}
	}()
	return listener
}

// TestHotReloadDisconnectsOnlyChangedUser 验证目标用户旧连接立即关闭，其他用户旧连接继续收发。
func TestHotReloadDisconnectsOnlyChangedUser(t *testing.T) {
	listener := reloadEcho(t)
	hash := common.SHA224String("alice")
	bob := common.SHA224String("bob")
	client := reloadClient(t, map[string]UserConfig{"alice": {Password: "alice", Rules: []string{"MATCH,DIRECT"}}, "bob": {Password: "bob", Rules: []string{"MATCH,DIRECT"}}})
	address, _ := net.ResolveTCPAddr("tcp", listener.Addr().String())
	metadata := &tunnel.Metadata{UserHash: hash, Address: tunnel.NewAddressFromHostPort("tcp", "127.0.0.1", address.Port)}
	aliceConnection, err := client.DialConnWithMetadata(metadata)
	if err != nil {
		t.Fatal(err)
	}
	defer aliceConnection.Close()
	metadata.UserHash = bob
	bobConnection, err := client.DialConnWithMetadata(metadata)
	if err != nil {
		t.Fatal(err)
	}
	defer bobConnection.Close()
	aliceConnection.SetDeadline(time.Now().Add(3 * time.Second))
	bobConnection.SetDeadline(time.Now().Add(3 * time.Second))
	if err = client.ReloadUser(&Config{Users: map[string]UserConfig{"alice": {Password: "alice", Rules: []string{"MATCH,REJECT"}}, "bob": {Password: "bob", Rules: []string{"MATCH,DIRECT"}}}}, hash); err != nil {
		t.Fatal(err)
	}
	if _, err = aliceConnection.Write([]byte("closed")); err == nil {
		t.Fatal("当前用户旧 TCP 连接没有立即关闭")
	}
	metadata.UserHash = hash
	if _, err = client.DialConnWithMetadata(metadata); err == nil {
		t.Fatal("当前用户新连接没有使用新规则")
	}
	if _, err = bobConnection.Write([]byte("alive")); err != nil {
		t.Fatal("其他用户旧 TCP 连接被关闭", err)
	}
	buffer := make([]byte, 5)
	if _, err = io.ReadFull(bobConnection, buffer); err != nil || string(buffer) != "alive" {
		t.Fatal("其他用户旧 TCP 连接不可用", err)
	}
	bobConnection.Close()
	client.mu.Lock()
	retired := len(client.retired)
	client.mu.Unlock()
	if retired != 0 {
		t.Fatal("旧连接结束后未回收旧快照")
	}
}

// TestHotReloadClosesBoundUDP 验证当前用户 UDP 会话立即关闭，其他用户 UDP 会话继续使用原通道。
func TestHotReloadClosesBoundUDP(t *testing.T) {
	client := reloadClient(t, map[string]UserConfig{"alice": {Password: "alice", Rules: []string{"MATCH,DIRECT"}}, "bob": {Password: "bob", Rules: []string{"MATCH,DIRECT"}}})
	alice, _ := client.DialPacket(nil)
	bob, _ := client.DialPacket(nil)
	a, b := alice.(*packetConn), bob.(*packetConn)
	aliceHash, bobHash := common.SHA224String("alice"), common.SHA224String("bob")
	if err := a.bind(a, aliceHash); err != nil {
		t.Fatal(err)
	}
	if err := b.bind(b, bobHash); err != nil {
		t.Fatal(err)
	}
	cfg := &Config{Users: map[string]UserConfig{"alice": {Password: "alice", Rules: []string{"MATCH,DIRECT"}}, "bob": {Password: "bob", Rules: []string{"MATCH,DIRECT"}}}}
	// 即使规则内容未改变，显式应用当前用户也应断开该用户旧会话。
	if err := client.ReloadUser(cfg, aliceHash); err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	closed := a.closed
	a.mu.Unlock()
	if !closed {
		t.Fatal("目标用户旧 UDP 会话没有关闭")
	}
	b.mu.Lock()
	closed = b.closed
	b.mu.Unlock()
	if closed {
		t.Fatal("其他用户 UDP 会话被关闭")
	}
	newer, err := client.DialPacket(nil)
	if err != nil {
		t.Fatal(err)
	}
	newer.Close()
	bob.Close()
	client.mu.Lock()
	retired := len(client.retired)
	client.mu.Unlock()
	if retired != 0 {
		t.Fatal("UDP 会话关闭后旧资源没有释放")
	}
}

// TestHotReloadFailureAndConcurrency 验证非法配置不生效，并发连接租约及重复重载不存在数据竞争。
func TestHotReloadFailureAndConcurrency(t *testing.T) {
	client := reloadClient(t, nil)
	initial := client.active
	if err := client.Reload(&Config{Users: map[string]UserConfig{"bad": {Hash: "invalid", Rules: []string{"MATCH,DIRECT"}}}}); err == nil || client.active != initial {
		t.Fatal("非法热更新替换了运行快照")
	}
	var group sync.WaitGroup
	for i := 0; i < 4; i++ {
		group.Add(1)
		go func() {
			defer group.Done()
			for j := 0; j < 30; j++ {
				snapshot, err := client.acquire()
				if err == nil {
					client.release(snapshot)
				}
			}
		}()
	}
	for i := 0; i < 15; i++ {
		if err := client.Reload(&Config{Users: map[string]UserConfig{"alice": {Hash: strings.Repeat("a", 56), Rules: []string{"MATCH,DIRECT"}}}}); err != nil {
			t.Fatal(err)
		}
	}
	group.Wait()
	if len(client.retired) != 0 {
		t.Fatal("空闲旧快照未回收")
	}
}
