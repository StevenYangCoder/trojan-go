package userrouter

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/p4gefau1t/trojan-go/tunnel"
)

// portRange 表示闭区间目标端口。
type portRange struct {
	// first 是区间起始端口。
	first int
	// last 是区间结束端口。
	last int
}

// rule 保存启动时完成校验的匹配条件和出口名称。
type rule struct {
	// kind 是 Clash 规则类型。
	kind string
	// value 是规范化后的域名或网络类型。
	value string
	// target 是用户出口名称或内置 DIRECT、REJECT。
	target string
	// subnet 是 IP 规则的网段。
	subnet *net.IPNet
	// ports 是目标端口区间列表。
	ports []portRange
	// noResolve 禁止为当前 IP 规则触发 DNS 查询。
	noResolve bool
}

// parseRule 校验支持的 Clash 规则子集，拒绝无法识别的类型和参数。
func parseRule(raw string) (rule, error) {
	parts := strings.Split(raw, ",")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	r := rule{kind: parts[0]}
	if r.kind == "MATCH" {
		if len(parts) != 2 || parts[1] == "" {
			return r, fmt.Errorf("MATCH requires an outbound name")
		}
		r.target = parts[1]
		return r, nil
	}
	if len(parts) < 3 || len(parts) > 4 || parts[1] == "" || parts[2] == "" {
		return r, fmt.Errorf("invalid rule %q", raw)
	}
	r.value, r.target = parts[1], parts[2]
	if len(parts) == 4 {
		if (r.kind != "IP-CIDR" && r.kind != "IP-CIDR6") || parts[3] != "no-resolve" {
			return r, fmt.Errorf("unsupported rule option in %q", raw)
		}
		r.noResolve = true
	}

	// 在启动时编译匹配参数，避免流量进入后才发现无效配置。
	switch r.kind {
	case "DOMAIN", "DOMAIN-SUFFIX", "DOMAIN-KEYWORD":
		r.value = normalizeDomain(r.value)
		if r.value == "" {
			return r, fmt.Errorf("empty domain in %q", raw)
		}
	case "IP-CIDR", "IP-CIDR6":
		ip, subnet, err := net.ParseCIDR(r.value)
		if err != nil || (r.kind == "IP-CIDR") != (ip.To4() != nil) {
			return r, fmt.Errorf("invalid network in %q", raw)
		}
		r.subnet = subnet
	case "DST-PORT":
		for _, item := range strings.Split(r.value, "/") {
			bounds := strings.Split(item, "-")
			if len(bounds) > 2 {
				return r, fmt.Errorf("invalid port range in %q", raw)
			}
			first, err := strconv.Atoi(bounds[0])
			if err != nil || first < 1 || first > 65535 {
				return r, fmt.Errorf("invalid port in %q", raw)
			}
			last := first
			if len(bounds) == 2 {
				last, err = strconv.Atoi(bounds[1])
				if err != nil || last < first || last > 65535 {
					return r, fmt.Errorf("invalid port range in %q", raw)
				}
			}
			r.ports = append(r.ports, portRange{first: first, last: last})
		}
	case "NETWORK":
		r.value = strings.ToLower(r.value)
		if r.value != "tcp" && r.value != "udp" {
			return r, fmt.Errorf("invalid network type in %q", raw)
		}
	default:
		return r, fmt.Errorf("unsupported rule type %q", r.kind)
	}
	return r, nil
}

// normalizeDomain 统一域名大小写并去掉 DNS 根域的末尾点。
func normalizeDomain(domain string) string {
	return strings.ToLower(strings.TrimSuffix(domain, "."))
}

// matchRequest 缓存一次路由过程中的 DNS 结果，不修改共享目标地址。
type matchRequest struct {
	// ctx 控制 DNS 查询的生命周期。
	ctx context.Context
	// address 是请求的原始目标。
	address *tunnel.Address
	// network 区分 TCP 和 UDP。
	network string
	// resolved 避免重复查询同一目标。
	resolved bool
	// ips 保存解析得到的所有地址。
	ips []net.IP
}

// matches 检查单条规则，只有需要解析的 IP 规则才触发 DNS。
func (r rule) matches(request *matchRequest) (bool, error) {
	address := request.address
	domain := normalizeDomain(address.DomainName)
	switch r.kind {
	case "MATCH":
		return true, nil
	case "DOMAIN":
		return address.AddressType == tunnel.DomainName && domain == r.value, nil
	case "DOMAIN-SUFFIX":
		return address.AddressType == tunnel.DomainName && (domain == r.value || strings.HasSuffix(domain, "."+r.value)), nil
	case "DOMAIN-KEYWORD":
		return address.AddressType == tunnel.DomainName && strings.Contains(domain, r.value), nil
	case "NETWORK":
		return request.network == r.value, nil
	case "DST-PORT":
		for _, ports := range r.ports {
			if address.Port >= ports.first && address.Port <= ports.last {
				return true, nil
			}
		}
	case "IP-CIDR", "IP-CIDR6":
		if address.IP != nil {
			return r.subnet.Contains(address.IP), nil
		}
		if !request.resolved && !r.noResolve {
			request.resolved = true
			ips, err := net.DefaultResolver.LookupIPAddr(request.ctx, address.DomainName)
			if err != nil {
				return false, fmt.Errorf("user routing DNS lookup failed: %w", err)
			}
			for _, ip := range ips {
				request.ips = append(request.ips, ip.IP)
			}
		}
		for _, ip := range request.ips {
			if r.subnet.Contains(ip) {
				return true, nil
			}
		}
	}
	return false, nil
}
