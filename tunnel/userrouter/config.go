package userrouter

import (
	"bytes"
	"encoding/json"
	"fmt"

	"gopkg.in/yaml.v3"

	"github.com/p4gefau1t/trojan-go/config"
)

// Name 标识服务端的用户出站路由配置。
const Name = "USER_ROUTER"

// Config 保存按用户隔离的路由配置。
type Config struct {
	// Users 使用可读名称组织用户，实际身份由密码或哈希绑定。
	Users map[string]UserConfig `json:"user_routing" yaml:"user-routing"`
}

// UserConfig 保存一个已认证用户的出口和有序规则。
type UserConfig struct {
	// Password 绑定现有 Trojan 密码，不会自动创建认证用户。
	Password string `json:"password" yaml:"password"`
	// Hash 绑定已有的 SHA224 用户哈希，与 Password 二选一。
	Hash string `json:"hash" yaml:"hash"`
	// Proxies 定义该用户独占的命名 SOCKS5 出口。
	Proxies []ProxyConfig `json:"proxies" yaml:"proxies"`
	// Rules 使用 Clash 风格规则，必须以 MATCH 兜底。
	Rules []string `json:"rules" yaml:"rules"`
}

// ProxyConfig 对应本期支持的 Clash SOCKS5 节点字段。
type ProxyConfig struct {
	// Name 是规则引用的用户内唯一名称。
	Name string `json:"name" yaml:"name"`
	// Type 当前仅接受 socks5。
	Type string `json:"type" yaml:"type"`
	// Server 是落地代理的域名或 IP。
	Server string `json:"server" yaml:"server"`
	// Port 是落地代理监听端口。
	Port int `json:"port" yaml:"port"`
	// Username 是上游代理认证用户名。
	Username string `json:"username" yaml:"username"`
	// Password 是上游代理认证密码。
	Password string `json:"password" yaml:"password"`
	// UDP 表示节点支持 SOCKS5 UDP ASSOCIATE，默认不启用。
	UDP bool `json:"udp" yaml:"udp"`
}

// UnmarshalJSON 拒绝未支持的节点选项，避免将 TLS 等配置静默当作普通 SOCKS5。
func (p *ProxyConfig) UnmarshalJSON(data []byte) error {
	type plain ProxyConfig
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	return decoder.Decode((*plain)(p))
}

// UnmarshalYAML 对 YAML 节点执行与 JSON 相同的字段范围校验。
func (p *ProxyConfig) UnmarshalYAML(node *yaml.Node) error {
	allowed := map[string]bool{"name": true, "type": true, "server": true, "port": true, "username": true, "password": true, "udp": true}
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("SOCKS5 proxy must be a mapping")
	}
	for i := 0; i < len(node.Content); i += 2 {
		if !allowed[node.Content[i].Value] {
			return fmt.Errorf("unsupported SOCKS5 proxy field %q", node.Content[i].Value)
		}
	}
	type plain ProxyConfig
	return node.Decode((*plain)(p))
}

// init 注册模块配置，使 JSON 和 YAML 均能解析用户路由。
func init() {
	config.RegisterConfigCreator(Name, func() interface{} { return new(Config) })
}
