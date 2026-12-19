# Tag 和版本号约定

`trojan-web` 与二开的 `trojan-go` 后续统一使用：

```text
v主版本.次版本.修订号.YYYYMMDDHHmmss
```

例如 `v1.2.3.20260413125912`、`v0.2.1.20260413125912`、`v10.23.16.20260413125912`。前三段均为非负整数，不带多余前导零；最后 14 位是本次构建的 UTC 时间，依次为年、月、日、时、分、秒。示例表示 2026-04-13 12:59:12 UTC（北京时间 20:59:12）。

Tag、GitHub Release 名称、制品内程序版本必须完全一致。每次发布使用新的时间戳，不覆盖或移动已发布 Tag，不在版本后追加 `user-routing`、`dev` 等后缀。功能版本按变更调整；重新构建同一功能版本时保留前三段并生成新的构建时间。时间戳在发起发布构建时生成，CI 直接沿用完整 Tag，不再次生成版本号。

在待发布提交上生成并推送 Tag：

```bash
version="v0.2.1.$(date -u +%Y%m%d%H%M%S)"
python3 scripts/validate-release-version.py "$version"
git tag "$version"
git push origin "$version"
```

本地构建使用同一版本：`bash scripts/build-release.sh "$version"`。构建脚本会拒绝格式错误和无效日期。两个项目独立发布、独立编号；联合发布可以使用相同构建时间。旧 Tag 和 Release 保留以便回滚，安装脚本继续兼容旧格式。

`trojan-web/install.sh` 自动更新时，在具有所需制品及 `SHA256SUMS` 的非草稿 Release 中按 `published_at` 降序选择，缺失时参考 `created_at`，不依赖 API 返回顺序或版本字符串字典序。显式指定 `--version` / `--core-version` 则使用指定版本。
