# Tag 和版本号约定

`trojan-web` 与二开的 `trojan-go` 后续统一使用三段版本号：

```text
v主版本.次版本.修订号
```

例如 `v0.2.0`、`v1.2.3`、`v10.23.16`。三段均为非负整数，不带多余前导零，不追加构建时间、`user-routing`、`dev` 等后缀。构建时间单独记录在发行说明和程序构建信息中。

Tag、GitHub Release 名称、制品内程序版本必须完全一致。修复问题递增修订号（如 `v0.2.0` → `v0.2.1`），新增兼容功能递增次版本，重大不兼容变更递增主版本。已发布版本不覆盖、不移动 Tag；变更后的制品使用新版本号。

在待发布提交上创建并推送 Tag：

```bash
version=v1.0.0
python3 scripts/validate-release-version.py "$version"
git tag "$version"
git push origin "$version"
```

本地构建使用同一版本：`bash scripts/build-release.sh "$version"`。构建脚本会拒绝不符合三段格式的版本。两个项目独立发布、独立编号。历史 Tag 保留用于追溯，安装脚本继续支持显式指定历史版本。

`trojan-web/install.sh` 自动更新时，在具有所需制品及 `SHA256SUMS` 的非草稿 Release 中按 `published_at` 降序选择，缺失时参考 `created_at`，不依赖 API 返回顺序或版本字符串字典序。显式指定 `--version` / `--core-version` 则使用指定版本。

正式发行从 `main` 分支创建 Tag，使用正式 GitHub Release，不标记为预发布。发布前将开发提交 rebase 到最新 `main` 并快进合入；发布说明、Tag 和程序版本均使用同一个版本号。`v1.0.0` 是二开项目的首个正式版，包含此前已验证的用户路由、代理出站和热更新能力。
