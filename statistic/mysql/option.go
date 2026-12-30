package mysql

import (
	"flag"
	"fmt"
	"github.com/p4gefau1t/trojan-go/common"
	"github.com/p4gefau1t/trojan-go/option"
)

// capabilityOption 提供无副作用的采集能力查询。
type capabilityOption struct {
	// enabled 是否输出采集协议版本。
	enabled *bool
}

// Name 返回独立处理器名称。
func (*capabilityOption) Name() string { return "traffic-statistics-capabilities" }

// Priority 确保查询能力时无需读取配置或访问数据库。
func (*capabilityOption) Priority() int { return 20 }

// Handle 返回分钟采集协议版本。
func (o *capabilityOption) Handle() error {
	if !*o.enabled {
		return common.NewError("not set")
	}
	fmt.Println(`{"traffic_statistics":1}`)
	return nil
}

// init 注册能力查询参数。
func init() {
	option.RegisterHandler(&capabilityOption{enabled: flag.Bool("traffic-statistics-capabilities", false, "Display minute traffic statistics support")})
}
