---
title: "服务端按用户选择落地出口"
draft: false
weight: 12
---

服务端可以根据已经认证的 Trojan 用户、目标域名、IP、端口和 TCP/UDP 类型选择不同的 SOCKS5、HTTP 或 HTTPS 落地出口。不需要修改客户端协议，也不支持链式代理。

## 配置示例

在现有服务端配置中增加以下内容。完整示例见仓库的 `example/server-user-routing.yaml`。

```yaml
password:
  - alice-password
  - bob-password

user-routing:
  alice:
    password: alice-password
    proxies:
      - name: jp
        type: socks5
        server: 192.0.2.10
        port: 1080
        username: upstream-user
        password: upstream-password
        udp: true
      - name: us
        type: socks5
        server: 192.0.2.20
        port: 1080
        udp: true
    rules:
      - DOMAIN,api.example.com,us
      - DOMAIN-SUFFIX,example.com,jp
      - IP-CIDR,203.0.113.0/24,us,no-resolve
      - DST-PORT,25,REJECT
      - MATCH,jp
  bob:
    password: bob-password
```

`alice` 和 `bob` 是本地配置名称。每个用户必须通过 `password` 或 `hash` 二选一绑定已有认证身份；`hash` 是 Trojan 使用的 56 位十六进制 SHA224 哈希，不是独立账户密码。用户路由配置不会自动创建认证用户。MySQL 用户同样可以通过 `hash` 绑定策略。

每个用户的出口名称相互隔离。同名出口可以指向不同节点，不能引用其他用户的出口。`DIRECT`、`REJECT` 是保留名称，不能用作节点名。

JSON 配置使用 `user_routing`，内部节点字段与上述 YAML 相同。

## Clash 语法兼容范围

`proxies` 支持 `type: socks5`、`type: http` 和 `type: https`，字段为 `name`、`type`、`server`、`port`、`username`、`password`、`udp`。`https` 是本项目的明确扩展，表示通过 TLS 连接 HTTP 代理；使用系统证书信任并校验上游主机名。HTTP/HTTPS 只支持 TCP，不能启用 `udp: true`。其他节点字段会被拒绝，例如不支持 `tls: true`，应改用 `type: https`。上游账号密码仅用于向落地代理认证，不使用入站 Trojan 用户身份。

`rules` 支持下列 Clash 风格规则。这是明确的语法子集，不是完整 Clash/Mihomo 配置兼容层；`user-routing` 外层是本项目扩展。

| 规则 | 示例 | 含义 |
| --- | --- | --- |
| DOMAIN | `DOMAIN,api.example.com,jp` | 完整域名 |
| DOMAIN-SUFFIX | `DOMAIN-SUFFIX,example.com,jp` | 根域和子域，排除 `notexample.com` |
| DOMAIN-KEYWORD | `DOMAIN-KEYWORD,example,jp` | 域名包含关键词 |
| IP-CIDR | `IP-CIDR,192.0.2.0/24,jp,no-resolve` | IPv4 网段 |
| IP-CIDR6 | `IP-CIDR6,2001:db8::/32,jp,no-resolve` | IPv6 网段 |
| DST-PORT | `DST-PORT,80/443/8000-8080,jp` | 单端口、端口列表或闭区间 |
| NETWORK | `NETWORK,udp,jp` | TCP 或 UDP |
| MATCH | `MATCH,jp` | 默认出口 |

规则从上到下匹配，第一条适用规则决定出口。配置了规则时，最后一条必须是 `MATCH`，且不能提前出现。错误类型、非法参数、未知出口和重复用户身份会导致启动失败。

`DIRECT` 直接从当前服务器连接目标，不继承全局 `forward_proxy`。`REJECT` 拒绝 TCP 连接；对 UDP 只丢弃命中的数据报，保留关联以处理其他目标。

对于 UDP，未设置 `udp: true` 的节点会被跳过，继续检查后面的规则；没有可用出口时返回错误，不隐式改为直连。声明 UDP 支持并不替代上游真实能力，落地必须支持 UDP ASSOCIATE，且服务器必须能访问其 UDP 中继端口。

## 默认行为与身份隐私

- 没有配置 `user-routing` 时，保持原有服务端行为，默认 Freedom 直接连接目标；显式启用的旧路由或 `forward_proxy` 仍按原配置工作。
- 已认证但没有配置用户策略的用户，同样使用原有服务端出站。
- 用户配置存在，但没有任何 `proxies` 和 `rules` 时，默认 `MATCH,DIRECT`。
- 用户配置了落地而未配置规则时，启动报错，要求明确默认出口。
- 已配置用户策略的请求由该用户规则决定，不再经过全局旧 Router。
- 用户哈希只在服务端内部元信息中传递，覆盖普通连接、Mux 子连接和 UDP 数据报，不写入目标业务数据、HTTP 头或出站地址报文。目标仍可看到实际出口 IP 和应用自身发送的内容。
- 单个 TCP 连接固定使用选中的出口；UDP 在同一用户关联内按每个目标选路并复用出口。上游故障返回错误，不自动直连或切换其他节点。

## 域名与更新

域名匹配要求客户端提供目标域名；只有 IP 时不会反查域名，也不读取加密 HTTPS 内的 URL 路径。

IP 规则遇到域名目标且未指定 `no-resolve` 时，会在当前服务器上解析所有返回 IP，仅用于规则匹配，仍将原始目标地址交给出口。DNS 查询失败会返回错误。`no-resolve` 不触发解析，但可使用当前匹配过程中已有的解析结果。若希望由 SOCKS5 落地解析目标，优先使用域名规则并为 IP 规则指定 `no-resolve`。

配置在启动时加载，之后可通过下述本机控制接口热更新。配合 trojan-web v0.3.0，可在管理页面保存节点或修改规则后立即热更新，无需额外应用按钮。不支持代理组、订阅、`RULE-SET`、`GEOIP` 或 `GEOSITE`。

## 单用户立即热更新

文件启动的服务端会在配置旁创建 `<配置路径>.routing.sock`，权限为 `0600`，只接受同一系统权限下的管理端通过本机 Unix socket 提交的重载请求，不新增 TCP 监听端口。

管理端只写入当前用户的已保存路由，并绑定完整配置的 SHA-256 摘要。内核先编译、校验新快照，成功后切换并立即关闭当前用户的旧 TCP 出站、Mux 子流及 UDP 会话，新连接使用新规则；其他用户已有连接保持不变。非法配置不会替换运行快照。连接全部结束的旧快照会自动释放。

`-user-routing-reload-capabilities` 返回 `{"user_routing_reload":1}`。旧的 `-user-routing-capabilities` 响应保持兼容。通过 stdin 启动没有固定配置文件时，不启用文件热更新接口。首次从旧内核升级仍需重启一次，后续路由更新无需重启代理进程。

`-user-routing-outbound-capabilities` 返回 `{"user_routing_outbounds":1}`，表示支持 HTTP/HTTPS 出站。管理端支持自动识别，优先级为 SOCKS5 → HTTPS → HTTP；内核只接收已识别的明确类型，不接受 `auto`，不会在每条业务连接上重新探测，也不会在代理故障后静默直连。
