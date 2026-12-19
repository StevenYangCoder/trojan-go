#!/usr/bin/env bash
# 构建二开内核的 Linux 发行包，不执行发布或修改运行配置。
set -euo pipefail
version="${1:?用法: bash scripts/build-release.sh v0.2.0}"
python3 "$(dirname "$0")/validate-release-version.py" "$version" >/dev/null
build_date="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
cd "$(dirname "$0")/.."
commit="$(git rev-parse HEAD)"
output="$PWD/build/release"
mkdir -p "$output"
for arch in amd64 arm64; do
    package="linux-$arch"
    [[ "$arch" != arm64 ]] || package=linux-armv8
    stage="$output/$package"
    mkdir -p "$stage"
    CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -tags full -trimpath \
        -ldflags="-s -w -X github.com/p4gefau1t/trojan-go/constant.Version=$version -X github.com/p4gefau1t/trojan-go/constant.Commit=$commit" \
        -o "$stage/trojan-go" .
    cp LICENSE "$stage/LICENSE"
    cp docs/content/advance/user-routing.md "$stage/USER_ROUTING.md"
    cp docs/versioning.md "$stage/VERSIONING.md"
    cp CHANGELOG.md "$stage/CHANGELOG.md"
    cp docs/traffic-statistics.md "$stage/TRAFFIC_STATISTICS.md"
    cp example/server-user-routing.yaml "$stage/server-user-routing.yaml"
    python3 - "$stage" "$output/trojan-go-$package.zip" <<'PY'
import pathlib,sys,zipfile
stage=pathlib.Path(sys.argv[1])
with zipfile.ZipFile(sys.argv[2],'w',compression=zipfile.ZIP_DEFLATED) as archive:
    for source in sorted(stage.iterdir()):archive.write(source,source.name)
PY
    if [[ "$(uname -s)" == Linux && "$(uname -m)" == x86_64 && "$arch" == amd64 ]]; then
        [[ "$("$stage/trojan-go" -user-routing-capabilities)" == '{"user_routing":1}' ]]
        [[ "$("$stage/trojan-go" -user-routing-outbound-capabilities)" == '{"user_routing_outbounds":1}' ]]
        [[ "$("$stage/trojan-go" -traffic-statistics-capabilities)" == '{"traffic_statistics":1}' ]]
        "$stage/trojan-go" -version
    fi
done
python3 - "$output" <<'PY'
import hashlib,pathlib,sys
output=pathlib.Path(sys.argv[1])
(output/'SHA256SUMS').write_text(''.join(f'{hashlib.sha256(p.read_bytes()).hexdigest()}  {p.name}\n' for p in sorted(output.glob('trojan-go-*.zip'))))
PY
cat > "$output/RELEASE_NOTES.md" <<NOTES
二开 trojan-go 用户出站与路由版本。

版本：$version
构建时间（UTC）：$build_date
源码提交：$commit

完整更新内容见 CHANGELOG.md。本版正式发布 1 分钟流量采集、小时和天预归档、保存期清理及优雅停机最终刷新。

- Linux AMD64：trojan-go-linux-amd64.zip
- Linux ARM64：trojan-go-linux-armv8.zip
- 支持按用户隔离的 Clash 风格规则、SOCKS5 / HTTP / HTTPS 出站及 SOCKS5 TCP/UDP 转发。
- 解压后的 trojan-go 支持 -user-routing-capabilities，返回 user_routing=1。
- 支持单用户路由热更新，关闭当前用户旧连接，其他用户不受影响。
- -user-routing-reload-capabilities 返回 user_routing_reload=1。
- SHA256SUMS 提供全部发行包的 SHA-256 校验值。
NOTES
