package userrouter

import (
	"context"
	"errors"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/p4gefau1t/trojan-go/common"
	"github.com/p4gefau1t/trojan-go/config"
	"github.com/p4gefau1t/trojan-go/tunnel"
)

// TestRuleMatching 验证域名边界、地址族、端口区间和禁止解析语义。
func TestRuleMatching(t *testing.T) {
	tests := []struct {
		// rule 是用户填写的规则。
		rule string
		// host 是待匹配的目标。
		host string
		// port 是目标端口。
		port int
		// network 区分 TCP 和 UDP。
		network string
		// want 是预期结果。
		want bool
	}{
		{"DOMAIN,Example.COM,DIRECT", "EXAMPLE.com.", 80, "tcp", true},
		{"DOMAIN,example.com,DIRECT", "sub.example.com", 80, "tcp", false},
		{"DOMAIN-SUFFIX,example.com,DIRECT", "example.com", 80, "tcp", true},
		{"DOMAIN-SUFFIX,example.com,DIRECT", "sub.example.com", 80, "tcp", true},
		{"DOMAIN-SUFFIX,example.com,DIRECT", "notexample.com", 80, "tcp", false},
		{"DOMAIN-KEYWORD,example,DIRECT", "notexample.com", 80, "tcp", true},
		{"IP-CIDR,192.0.2.0/24,DIRECT,no-resolve", "192.0.2.8", 80, "tcp", true},
		{"IP-CIDR,192.0.2.0/24,DIRECT,no-resolve", "must-not-resolve.invalid", 80, "tcp", false},
		{"IP-CIDR6,2001:db8::/32,DIRECT", "2001:db8::8", 80, "tcp", true},
		{"IP-CIDR6,2001:db8::/32,DIRECT", "192.0.2.8", 80, "tcp", false},
		{"DST-PORT,80/443/8000-8080,DIRECT", "example.com", 8080, "tcp", true},
		{"DST-PORT,80/443/8000-8080,DIRECT", "example.com", 8081, "tcp", false},
		{"NETWORK,UDP,DIRECT", "example.com", 53, "udp", true},
		{"NETWORK,UDP,DIRECT", "example.com", 53, "tcp", false},
		{"MATCH,DIRECT", "example.com", 53, "udp", true},
	}
	for _, tt := range tests {
		t.Run(tt.rule+"/"+tt.host, func(t *testing.T) {
			r, err := parseRule(tt.rule)
			if err != nil {
				t.Fatal(err)
			}
			request := &matchRequest{ctx: context.Background(), address: tunnel.NewAddressFromHostPort(tt.network, tt.host, tt.port), network: tt.network}
			got, err := r.matches(request)
			if err != nil || got != tt.want {
				t.Fatalf("matched=%v, err=%v, want=%v", got, err, tt.want)
			}
			if strings.HasSuffix(tt.host, ".invalid") && request.resolved {
				t.Fatal("no-resolve triggered DNS")
			}
		})
	}
}

// policyClient 创建无需监听网络的配置测试实例。
func policyClient(t *testing.T, users map[string]UserConfig) (*Client, error) {
	t.Helper()
	ctx, err := config.WithJSONConfig(context.Background(), []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	ctx = config.WithConfig(ctx, Name, &Config{Users: users})
	client, err := NewClient(ctx, nil)
	if err != nil {
		return nil, err
	}
	c := client.(*Client)
	t.Cleanup(func() {
		c.cancel()
		for _, out := range c.owned {
			out.Close()
		}
	})
	return c, nil
}

// TestUserIsolationAndPriority 验证首条匹配、用户隔离、默认直连和 UDP 能力筛选。
func TestUserIsolationAndPriority(t *testing.T) {
	c, err := policyClient(t, map[string]UserConfig{
		"alice": {
			Password: "alice-secret",
			Proxies: []ProxyConfig{
				{Name: "exit", Type: "socks5", Server: "192.0.2.1", Port: 1080},
				{Name: "udp-exit", Type: "socks5", Server: "192.0.2.2", Port: 1080, UDP: true},
			},
			Rules: []string{"DOMAIN,blocked.example,REJECT", "DOMAIN-SUFFIX,example,exit", "NETWORK,udp,udp-exit", "MATCH,DIRECT"},
		},
		"bob": {Password: "bob-secret"},
	})
	if err != nil {
		t.Fatal(err)
	}
	aliceHash, bobHash := common.SHA224String("alice-secret"), common.SHA224String("bob-secret")
	metadata := &tunnel.Metadata{UserHash: aliceHash, Address: tunnel.NewAddressFromHostPort("tcp", "service.example", 443)}
	out, err := c.selectOutbound(metadata, "tcp")
	if err != nil || out != c.users[aliceHash].outbounds["exit"] {
		t.Fatalf("wrong TCP outbound: %v", err)
	}
	out, err = c.selectOutbound(metadata, "udp")
	if err != nil || out != c.users[aliceHash].outbounds["udp-exit"] {
		t.Fatalf("UDP did not skip TCP-only outbound: %v", err)
	}
	metadata.UserHash = bobHash
	out, err = c.selectOutbound(metadata, "tcp")
	if err != nil || out != c.users[bobHash].outbounds["DIRECT"] {
		t.Fatalf("user without outbound did not use direct: %v", err)
	}
	metadata.UserHash = aliceHash
	metadata.Address = tunnel.NewAddressFromHostPort("tcp", "blocked.example", 443)
	if _, err := c.selectOutbound(metadata, "tcp"); !errors.Is(err, errRejected) {
		t.Fatalf("first REJECT rule was bypassed: %v", err)
	}
	metadata.UserHash = ""
	if _, err := c.selectOutbound(metadata, "tcp"); err == nil {
		t.Fatal("missing authenticated identity was accepted")
	}
	metadata.UserHash = common.SHA224String("unconfigured-user")
	if out, err := c.selectOutbound(metadata, "tcp"); err != nil || out != c.fallback {
		t.Fatalf("unconfigured user lost legacy outbound: %v", err)
	}
}

// TestInvalidPoliciesFailClosed 验证错误配置在启动时失败且不能跨用户引用出口。
func TestInvalidPoliciesFailClosed(t *testing.T) {
	tests := map[string]UserConfig{
		"missing identity":       {Rules: []string{"MATCH,DIRECT"}},
		"two identities":         {Password: "secret", Hash: strings.Repeat("a", 56)},
		"bad hash":               {Hash: "not-a-hash"},
		"unknown rule":           {Password: "secret", Rules: []string{"PROCESS-NAME,app,DIRECT", "MATCH,DIRECT"}},
		"unknown outbound":       {Password: "secret", Rules: []string{"MATCH,another-users-exit"}},
		"missing MATCH":          {Password: "secret", Rules: []string{"DOMAIN,example.com,DIRECT"}},
		"early MATCH":            {Password: "secret", Rules: []string{"MATCH,DIRECT", "MATCH,REJECT"}},
		"bad CIDR":               {Password: "secret", Rules: []string{"IP-CIDR,2001:db8::/32,DIRECT", "MATCH,DIRECT"}},
		"bad port":               {Password: "secret", Rules: []string{"DST-PORT,65536,DIRECT", "MATCH,DIRECT"}},
		"unsupported option":     {Password: "secret", Rules: []string{"DOMAIN,example.com,DIRECT,no-resolve", "MATCH,DIRECT"}},
		"unsupported proxy":      {Password: "secret", Proxies: []ProxyConfig{{Name: "exit", Type: "unknown", Server: "192.0.2.1", Port: 1080}}, Rules: []string{"MATCH,exit"}},
		"reserved name":          {Password: "secret", Proxies: []ProxyConfig{{Name: "DIRECT", Type: "socks5", Server: "192.0.2.1", Port: 1080}}, Rules: []string{"MATCH,DIRECT"}},
		"outbound without rules": {Password: "secret", Proxies: []ProxyConfig{{Name: "exit", Type: "socks5", Server: "192.0.2.1", Port: 1080}}},
	}
	for name, user := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := policyClient(t, map[string]UserConfig{"user": user}); err == nil {
				t.Fatal("invalid configuration accepted")
			} else if strings.Contains(err.Error(), "secret") {
				t.Fatal("error exposed the user's password")
			}
		})
	}
	if _, err := policyClient(t, map[string]UserConfig{"a": {Password: "same"}, "b": {Hash: common.SHA224String("same")}}); err == nil {
		t.Fatal("duplicate user identity accepted")
	}
}

// TestCachedIPMatchesWithoutDNS 验证 no-resolve 仍能使用请求已携带的 IP。
func TestCachedIPMatchesWithoutDNS(t *testing.T) {
	r, err := parseRule("IP-CIDR,192.0.2.0/24,DIRECT,no-resolve")
	if err != nil {
		t.Fatal(err)
	}
	request := &matchRequest{address: &tunnel.Address{AddressType: tunnel.DomainName, DomainName: "unused.invalid", IP: net.ParseIP("192.0.2.1")}}
	if matched, err := r.matches(request); !matched || err != nil {
		t.Fatalf("cached IP not used: %v", err)
	}
}

// TestConfigFormats 验证两种配置格式都拒绝无法实现的上游传输选项。
func TestConfigFormats(t *testing.T) {
	for _, isJSON := range []bool{false, true} {
		for _, unsupported := range []bool{false, true} {
			var data string
			if isJSON {
				extra := ""
				if unsupported {
					extra = `,"tls":true`
				}
				data = `{"user_routing":{"alice":{"password":"secret","proxies":[{"name":"exit","type":"socks5","server":"192.0.2.1","port":1080` + extra + `}],"rules":["MATCH,exit"]}}}`
			} else {
				extra := ""
				if unsupported {
					extra = ", tls: true"
				}
				data = "user-routing:\n  alice:\n    password: secret\n    proxies:\n      - {name: exit, type: socks5, server: 192.0.2.1, port: 1080" + extra + "}\n    rules: [MATCH,exit]\n"
				// YAML 中含逗号的规则需保留为单个字符串。
				data = strings.Replace(data, "[MATCH,exit]", "['MATCH,exit']", 1)
			}
			var ctx context.Context
			var err error
			if isJSON {
				ctx, err = config.WithJSONConfig(context.Background(), []byte(data))
			} else {
				ctx, err = config.WithYAMLConfig(context.Background(), []byte(data))
			}
			if unsupported {
				if err == nil {
					t.Fatalf("unsupported proxy option accepted, JSON=%v", isJSON)
				}
				continue
			}
			if err != nil || len(config.FromContext(ctx, Name).(*Config).Users["alice"].Proxies) != 1 {
				t.Fatalf("valid config rejected, JSON=%v: %v", isJSON, err)
			}
		}
	}
}

// TestUDPAssociationLifecycle 验证拒绝数据报、身份固定、截止时间和关闭唤醒。
func TestUDPAssociationLifecycle(t *testing.T) {
	c, err := policyClient(t, map[string]UserConfig{"alice": {Password: "secret", Rules: []string{"MATCH,REJECT"}}})
	if err != nil {
		t.Fatal(err)
	}
	p := newPacketConn(c)
	defer p.Close()
	metadata := &tunnel.Metadata{UserHash: common.SHA224String("secret"), Address: tunnel.NewAddressFromHostPort("udp", "example.com", 53)}
	if n, err := p.WriteWithMetadata([]byte("drop"), metadata); n != 4 || err != nil {
		t.Fatalf("REJECT should drop only this datagram: %d, %v", n, err)
	}
	metadata.UserHash = common.SHA224String("another-user")
	if _, err := p.WriteWithMetadata([]byte("cross-user"), metadata); err == nil {
		t.Fatal("UDP association changed user identity")
	}
	p.SetReadDeadline(time.Now().Add(-time.Second))
	if _, _, err := p.ReadWithMetadata(make([]byte, 8)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("expired deadline ignored: %v", err)
	}
	p.SetReadDeadline(time.Time{})
	done := make(chan error, 1)
	go func() {
		_, _, err := p.ReadWithMetadata(make([]byte, 8))
		done <- err
	}()
	p.Close()
	select {
	case err := <-done:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("unexpected close result: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Close did not unblock UDP reader")
	}
}
