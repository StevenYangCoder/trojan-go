package userrouter

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/p4gefau1t/trojan-go/common"
	"github.com/p4gefau1t/trojan-go/config"
	"github.com/p4gefau1t/trojan-go/tunnel"
	"github.com/p4gefau1t/trojan-go/tunnel/freedom"
)

// errRejected 区分明确拒绝和出口建立失败，UDP 拒绝只丢弃当前数据报。
var errRejected = errors.New("user routing rejected request")

// outbound 保存已构造的出口和声明的 UDP 能力。
type outbound struct {
	// client 实际建立出口连接。
	client tunnel.Client
	// udp 表示是否允许通过该节点发送 UDP。
	udp bool
}

// userPolicy 保存单个认证用户的私有规则和出口。
type userPolicy struct {
	// rules 按配置顺序匹配。
	rules []rule
	// outbounds 仅包含当前用户可以引用的出口。
	outbounds map[string]*outbound
}

// Client 在服务端根据可信用户身份和目标选择出站。
type Client struct {
	// ctx 控制 DNS 查询和 UDP 会话生命周期。
	ctx context.Context
	// cancel 关闭本模块创建的会话。
	cancel context.CancelFunc
	// users 通过认证哈希索引用户策略，初始化后只读。
	users map[string]*userPolicy
	// fallback 保留没有配置策略的认证用户原有行为。
	fallback *outbound
	// owned 保存本模块创建并负责关闭的出口。
	owned []tunnel.Client
}

// NewClient 编译用户规则；未配置用户路由时直接返回原有出站。
func NewClient(ctx context.Context, fallback tunnel.Client) (tunnel.Client, error) {
	cfg := config.FromContext(ctx, Name).(*Config)
	if len(cfg.Users) == 0 {
		return fallback, nil
	}
	ctx, cancel := context.WithCancel(ctx)
	c := &Client{
		ctx: ctx, cancel: cancel,
		users:    make(map[string]*userPolicy),
		fallback: &outbound{client: fallback, udp: true},
	}
	success := false
	defer func() {
		if !success {
			cancel()
			for _, client := range c.owned {
				client.Close()
			}
		}
	}()

	// DIRECT 始终使用本机出口，不继承全局 forward_proxy。
	base := *config.FromContext(ctx, freedom.Name).(*freedom.Config)
	base.ForwardProxy = freedom.ForwardProxyConfig{}
	direct, err := freedom.NewClient(config.WithConfig(ctx, freedom.Name, &base), nil)
	if err != nil {
		return nil, err
	}
	c.owned = append(c.owned, direct)
	directOutbound := &outbound{client: direct, udp: true}

	// 排序保证配置错误的报告顺序稳定，且不把认证密码写入错误信息。
	names := make([]string, 0, len(cfg.Users))
	for name := range cfg.Users {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		user := cfg.Users[name]
		hash, err := userHash(user)
		if err != nil {
			return nil, fmt.Errorf("user-routing %q: %w", name, err)
		}
		if _, exists := c.users[hash]; exists {
			return nil, fmt.Errorf("user-routing %q: duplicate authenticated user", name)
		}
		policy, err := c.compilePolicy(ctx, user, base, directOutbound)
		if err != nil {
			return nil, fmt.Errorf("user-routing %q: %w", name, err)
		}
		c.users[hash] = policy
	}
	success = true
	return c, nil
}

// userHash 将明确绑定的密码或哈希转换为服务端认证标识。
func userHash(user UserConfig) (string, error) {
	if (user.Password == "") == (user.Hash == "") {
		return "", fmt.Errorf("specify exactly one of password and hash")
	}
	if user.Password != "" {
		return common.SHA224String(user.Password), nil
	}
	decoded, err := hex.DecodeString(user.Hash)
	if err != nil || len(decoded) != 28 {
		return "", fmt.Errorf("hash must be a 56-character SHA224 hex string")
	}
	return strings.ToLower(user.Hash), nil
}

// compilePolicy 创建用户独占出口并验证所有规则引用。
func (c *Client) compilePolicy(ctx context.Context, user UserConfig, base freedom.Config, direct *outbound) (*userPolicy, error) {
	policy := &userPolicy{outbounds: map[string]*outbound{"DIRECT": direct}}
	for _, proxy := range user.Proxies {
		if proxy.Name == "" || strings.TrimSpace(proxy.Name) != proxy.Name || strings.Contains(proxy.Name, ",") || proxy.Name == "REJECT" {
			return nil, fmt.Errorf("invalid or reserved proxy name %q", proxy.Name)
		}
		if _, exists := policy.outbounds[proxy.Name]; exists {
			return nil, fmt.Errorf("duplicate or reserved proxy name %q", proxy.Name)
		}
		if proxy.Type != "socks5" || proxy.Server == "" || proxy.Port < 1 || proxy.Port > 65535 {
			return nil, fmt.Errorf("proxy %q requires type socks5, server and valid port", proxy.Name)
		}
		if len(proxy.Username) > 255 || len(proxy.Password) > 255 || (proxy.Username == "" && proxy.Password != "") {
			return nil, fmt.Errorf("proxy %q has invalid SOCKS5 credentials", proxy.Name)
		}
		proxyConfig := base
		proxyConfig.ForwardProxy = freedom.ForwardProxyConfig{
			Enabled: true, ProxyHost: proxy.Server, ProxyPort: proxy.Port,
			Username: proxy.Username, Password: proxy.Password,
		}
		client, err := freedom.NewClient(config.WithConfig(ctx, freedom.Name, &proxyConfig), nil)
		if err != nil {
			return nil, fmt.Errorf("proxy %q: %w", proxy.Name, err)
		}
		c.owned = append(c.owned, client)
		policy.outbounds[proxy.Name] = &outbound{client: client, udp: proxy.UDP}
	}

	// 未配置落地和规则时按直连处理；配置了落地则要求明确兜底。
	if len(user.Proxies) == 0 && len(user.Rules) == 0 {
		user.Rules = []string{"MATCH,DIRECT"}
	}
	if len(user.Rules) == 0 {
		return nil, fmt.Errorf("rules must end with MATCH")
	}
	for i, raw := range user.Rules {
		r, err := parseRule(raw)
		if err != nil {
			return nil, fmt.Errorf("rule %d: %w", i+1, err)
		}
		if (r.kind == "MATCH") != (i == len(user.Rules)-1) {
			return nil, fmt.Errorf("only the final rule must be MATCH")
		}
		if r.target != "REJECT" && policy.outbounds[r.target] == nil {
			return nil, fmt.Errorf("rule %d refers to unknown proxy %q", i+1, r.target)
		}
		policy.rules = append(policy.rules, r)
	}
	return policy, nil
}

// selectOutbound 按首条可用匹配规则选出口，UDP 跳过未声明支持 UDP 的节点。
func (c *Client) selectOutbound(metadata *tunnel.Metadata, network string) (*outbound, error) {
	if metadata == nil || metadata.Address == nil || metadata.UserHash == "" {
		return nil, fmt.Errorf("user routing requires authenticated request metadata")
	}
	policy := c.users[metadata.UserHash]
	if policy == nil {
		return c.fallback, nil
	}
	request := &matchRequest{ctx: c.ctx, address: metadata.Address, network: network}
	for _, r := range policy.rules {
		matched, err := r.matches(request)
		if err != nil {
			return nil, err
		}
		if !matched {
			continue
		}
		if r.target == "REJECT" {
			return nil, errRejected
		}
		out := policy.outbounds[r.target]
		if network == "udp" && !out.udp {
			continue
		}
		return out, nil
	}
	return nil, fmt.Errorf("no matching outbound supports %s", network)
}

// DialConn 拒绝缺少身份的调用，防止绕过已经启用的用户路由。
func (c *Client) DialConn(*tunnel.Address, tunnel.Tunnel) (tunnel.Conn, error) {
	return nil, fmt.Errorf("user routing requires DialConnWithMetadata")
}

// DialConnWithMetadata 根据已认证用户和目标建立 TCP 出站。
func (c *Client) DialConnWithMetadata(metadata *tunnel.Metadata) (tunnel.Conn, error) {
	out, err := c.selectOutbound(metadata, "tcp")
	if err != nil {
		return nil, err
	}
	return out.client.DialConn(metadata.Address, nil)
}

// DialPacket 创建延迟选路的 UDP 会话，按每个数据报的目标复用相应出口。
func (c *Client) DialPacket(tunnel.Tunnel) (tunnel.PacketConn, error) {
	return newPacketConn(c), nil
}

// Close 取消本模块会话并关闭自己创建的出口和原有默认出站。
func (c *Client) Close() error {
	c.cancel()
	for _, client := range c.owned {
		client.Close()
	}
	return c.fallback.client.Close()
}
