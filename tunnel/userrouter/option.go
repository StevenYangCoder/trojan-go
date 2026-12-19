package userrouter

import (
	"flag"
	"fmt"

	"github.com/p4gefau1t/trojan-go/common"
	"github.com/p4gefau1t/trojan-go/option"
)

// capabilityOption 允许管理端在应用路由前确认内核支持此配置版本。
type capabilityOption struct {
	// enabled 由命令行能力查询参数设置。
	enabled *bool
	// outbounds 单独查询 HTTP/HTTPS 出站能力。
	outbounds *bool
	// reload 单独查询热更新能力，保持旧能力响应向后兼容。
	reload *bool
}

// Name 返回独立的能力查询处理器名称。
func (*capabilityOption) Name() string { return "user-routing-capabilities" }

// Priority 确保只查询能力时不读取配置或创建监听。
func (*capabilityOption) Priority() int { return 20 }

// Handle 输出固定版本标记，不涉及用户配置或认证信息。
func (o *capabilityOption) Handle() error {
	if !*o.enabled && !*o.reload && !*o.outbounds {
		return common.NewError("not set")
	}
	if *o.outbounds {
		fmt.Println(`{"user_routing_outbounds":1}`)
	} else if *o.reload {
		fmt.Println(`{"user_routing_reload":1}`)
	} else {
		fmt.Println(`{"user_routing":1}`)
	}
	return nil
}

// init 注册供管理端调用的无副作用能力查询。
func init() {
	option.RegisterHandler(&capabilityOption{outbounds: flag.Bool("user-routing-outbound-capabilities", false, "Display HTTP/HTTPS outbound support"), enabled: flag.Bool("user-routing-capabilities", false, "Display supported user routing config version"), reload: flag.Bool("user-routing-reload-capabilities", false, "Display user routing hot reload support")})
}
