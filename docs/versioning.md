# Tag 和版本号约定

分支来源、rebase、压缩单提交、修复分支命名与发布流程统一见[项目 Gitflow 技能](../.agents/skills/project-gitflow/SKILL.md)。两个项目均按此约定执行。

| 来源 | Tag 示例 | GitHub Release |
| --- | --- | --- |
| main | `v1.2.3` | 正式版，`prerelease=false` |
| dev | `v1.3.0-dev.1` | 仅预发布，`prerelease=true`，不设为正式 Latest |
| feature / fix | 禁止创建发行 Tag | 禁止发布 |

正式版保持 `v主版本.次版本.修订号`，三段为非负整数且不带多余前导零，不追加构建时间。构建时间单独记录。dev 使用独立预发布标签，避免占用正式版 Tag；正式版与预发布版都要求 Tag、Release 名称、制品内版本一致。

修复递增修订号，兼容功能递增次版本，重大不兼容变更递增主版本。已发布 Tag 不覆盖、不移动。每次 dev 或正式修复进入 main，必须在更新后的 main 提交创建新的正式 Tag。

当前 `scripts/validate-release-version.py` 仍仅接受正式三段版本，现有 Tag 发布工作流仍一律创建正式 Release。按新约定发布 dev 预发布版前，必须先适配并验证版本校验器、CI 分支/发布类型门禁，以及正式安装入口对预发布版的选择策略；本次技能落地不代表这些自动化已修改。

本地构建使用同一版本参数，例如 `bash scripts/build-release.sh v1.2.3`。两个项目独立编号和发布，正式管理端与二开内核必须验证版本兼容性。

历史 Tag 保留用于追溯。`v1.0.0` 及此前版本的历史合入方式不追溯改写；本技能从后续开发开始执行。
