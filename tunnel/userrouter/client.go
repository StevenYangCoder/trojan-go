package userrouter

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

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
	// signature 用于比较用户策略是否实际发生变化。
	signature string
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
	// rootCtx 是所有配置快照的共同父上下文，替换快照不会关闭它。
	rootCtx context.Context
	// rootCancel 仅在整个代理关闭时触发。
	rootCancel context.CancelFunc
	// mu 保护活动快照及租约引用计数。
	mu sync.Mutex
	// active 指向新会话应使用的不可变快照。
	active *Client
	// retired 保存仍有连接引用的旧快照。
	retired map[*Client]bool
	// connections 按认证身份记录活动 TCP 出站，更新时只关闭目标用户。
	connections map[*leasedConn]string
	// packets 按认证身份记录已绑定用户的 UDP 会话。
	packets map[*packetConn]string
	// leases 是当前快照仍被 TCP 或 UDP 会话引用的数量。
	leases int
	// closed 防止关闭后创建新会话。
	closed bool
	// users 通过认证哈希索引用户策略，快照构造后只读。
	users map[string]*userPolicy
	// fallback 保留没有配置策略的认证用户原有行为。
	fallback *outbound
	// owned 保存本模块创建并负责关闭的出口。
	owned []tunnel.Client
}

// NewClient 始终安装支持热更新的路由层，包括初始未配置用户的情况。
func NewClient(ctx context.Context, fallback tunnel.Client) (tunnel.Client, error) {
	rootCtx, cancel := context.WithCancel(ctx)
	cfg := config.FromContext(rootCtx, Name).(*Config)
	current, err := compileClient(rootCtx, cfg, fallback)
	if err != nil {
		cancel()
		return nil, err
	}
	current.rootCtx = rootCtx
	current.rootCancel = cancel
	current.active = current
	current.retired = make(map[*Client]bool)
	current.connections = make(map[*leasedConn]string)
	current.packets = make(map[*packetConn]string)
	return current, nil
}

// compileClient 独立构造不可变快照，校验失败时释放新出口而不影响旧快照。
func compileClient(ctx context.Context, cfg *Config, fallback tunnel.Client) (*Client, error) {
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
	encoded, _ := json.Marshal(user)
	policy := &userPolicy{signature: string(encoded), outbounds: map[string]*outbound{"DIRECT": direct}}
	for _, proxy := range user.Proxies {
		if proxy.Name == "" || strings.TrimSpace(proxy.Name) != proxy.Name || strings.Contains(proxy.Name, ",") || proxy.Name == "REJECT" {
			return nil, fmt.Errorf("invalid or reserved proxy name %q", proxy.Name)
		}
		if _, exists := policy.outbounds[proxy.Name]; exists {
			return nil, fmt.Errorf("duplicate or reserved proxy name %q", proxy.Name)
		}
		if (proxy.Type != "socks5" && proxy.Type != "http" && proxy.Type != "https") || proxy.Server == "" || strings.ContainsAny(proxy.Server, "/ \t\r\n") || proxy.Port < 1 || proxy.Port > 65535 {
			return nil, fmt.Errorf("proxy %q requires socks5/http/https, server and valid port", proxy.Name)
		}
		if len(proxy.Username) > 255 || len(proxy.Password) > 255 || (proxy.Username == "" && proxy.Password != "") {
			return nil, fmt.Errorf("proxy %q has invalid proxy credentials", proxy.Name)
		}
		if proxy.Type != "socks5" {
			if proxy.UDP {
				return nil, fmt.Errorf("proxy %q: HTTP CONNECT does not support UDP", proxy.Name)
			}
			client := newHTTPClient(ctx, proxy)
			c.owned = append(c.owned, client)
			policy.outbounds[proxy.Name] = &outbound{client: client}
			continue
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
	snapshot, err := c.acquire()
	if err != nil {
		return nil, err
	}
	out, err := snapshot.selectOutbound(metadata, "tcp")
	if err != nil {
		c.release(snapshot)
		return nil, err
	}
	connection, err := out.client.DialConn(metadata.Address, nil)
	if err != nil {
		c.release(snapshot)
		return nil, err
	}
	lease := &leasedConn{Conn: connection}
	lease.release = func() { c.mu.Lock(); delete(c.connections, lease); c.mu.Unlock(); c.release(snapshot) }
	c.mu.Lock()
	invalid := c.closed || !sameUserPolicy(snapshot, c.active, metadata.UserHash)
	if !invalid {
		c.connections[lease] = metadata.UserHash
	}
	c.mu.Unlock()
	if invalid {
		lease.Close()
		return nil, fmt.Errorf("user routing changed; reconnect")
	}
	return lease, nil
}

// DialPacket 创建按用户登记的 UDP 会话，目标用户热更新时会主动关闭旧会话。
func (c *Client) DialPacket(tunnel.Tunnel) (tunnel.PacketConn, error) {
	snapshot, err := c.acquire()
	if err != nil {
		return nil, err
	}
	packet := newManagedPacketConn(snapshot, func(packet *packetConn) { c.mu.Lock(); delete(c.packets, packet); c.mu.Unlock(); c.release(snapshot) }, func(packet *packetConn, hash string) error {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.closed || !sameUserPolicy(snapshot, c.active, hash) {
			return fmt.Errorf("user routing changed; reconnect")
		}
		c.packets[packet] = hash
		return nil
	})
	return packet, nil
}

// Close 停止全部活动及历史快照，并关闭原默认出口。
func (c *Client) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	snapshots := []*Client{c.active}
	for snapshot := range c.retired {
		snapshots = append(snapshots, snapshot)
	}
	connections := make([]*leasedConn, 0, len(c.connections))
	for connection := range c.connections {
		connections = append(connections, connection)
	}
	c.mu.Unlock()
	for _, connection := range connections {
		connection.Close()
	}
	c.rootCancel()
	for _, snapshot := range snapshots {
		snapshot.dispose()
	}
	if c.fallback.client != nil {
		return c.fallback.client.Close()
	}
	return nil
}

// leasedConn 在 TCP 连接关闭后释放对应路由快照。
type leasedConn struct {
	// Conn 保留原连接元信息及所有标准网络方法。
	tunnel.Conn
	// once 确保重复关闭时只释放一次租约。
	once sync.Once
	// release 是拥有者提供的快照释放函数。
	release func()
}

// Close 先关闭网络连接，再释放快照引用。
func (c *leasedConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.release)
	return err
}

// acquire 为新会话持有当前快照，避免热更新回收正在使用的出口。
func (c *Client) acquire() (*Client, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, fmt.Errorf("user router closed")
	}
	snapshot := c.active
	snapshot.leases++
	return snapshot, nil
}

// release 在最后一个旧会话结束时回收旧出口，不保留无界历史配置。
func (c *Client) release(snapshot *Client) {
	c.mu.Lock()
	snapshot.leases--
	reclaim := c.retired[snapshot] && snapshot.leases == 0
	if reclaim {
		delete(c.retired, snapshot)
	}
	c.mu.Unlock()
	if reclaim {
		snapshot.dispose()
	}
}

// dispose 只取消本快照创建的出口，不影响其他快照和默认出口。
func (c *Client) dispose() {
	c.cancel()
	for _, client := range c.owned {
		client.Close()
	}
}

// sameUserPolicy 比较一个认证用户的策略，未配置用户继续使用相同的默认出口。
func sameUserPolicy(a, b *Client, hash string) bool {
	x, y := a.users[hash], b.users[hash]
	if x == nil || y == nil {
		return x == nil && y == nil
	}
	return x.signature == y.signature
}

// Reload 原子切换配置并关闭策略发生变化的用户的旧连接，其他用户不受影响。
func (c *Client) Reload(cfg *Config) error { return c.ReloadUser(cfg, "") }

// ReloadUser 立即应用目标用户并关闭其所有旧连接；不会重启服务或关闭其他用户连接。
func (c *Client) ReloadUser(cfg *Config, targetHash string) error {
	next, err := compileClient(c.rootCtx, cfg, c.fallback.client)
	if err != nil {
		return err
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		next.dispose()
		return fmt.Errorf("user router closed")
	}
	previous := c.active
	c.active = next
	retained := previous.leases > 0
	if retained {
		c.retired[previous] = true
	}
	connections := []*leasedConn{}
	packets := []*packetConn{}
	for connection, hash := range c.connections {
		if hash == targetHash || !sameUserPolicy(previous, next, hash) {
			connections = append(connections, connection)
		}
	}
	for packet, hash := range c.packets {
		if hash == targetHash || !sameUserPolicy(previous, next, hash) {
			packets = append(packets, packet)
		}
	}
	c.mu.Unlock()
	for _, connection := range connections {
		connection.Close()
	}
	for _, packet := range packets {
		packet.Close()
	}
	if !retained {
		previous.dispose()
	}
	return nil
}
