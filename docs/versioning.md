# Tag 和版本号约定

分支来源、rebase、压缩单提交、修复分支命名与发布流程统一见[项目 Gitflow 技能](../.agents/skills/project-gitflow/SKILL.md)。两个项目均按此约定执行。

| 来源 | Tag 示例 | GitHub Release |
| --- | --- | --- |
| main | `v1.2.3` | 正式版，`prerelease=false` |
| dev | `v1.3.0-dev.1` | 仅预发布，`prerelease=true`，不设为正式 Latest |
| feature / fix | 禁止创建发行 Tag | 禁止发布 |

正式版保持 `v主版本.次版本.修订号`，三段为非负整数且不带多余前导零，不追加构建时间。构建时间单独记录。dev 使用独立预发布标签，避免占用正式版 Tag；正式版与预发布版都要求 Tag、Release 名称、制品内版本一致。

修复递增修订号，兼容功能递增次版本，重大不兼容变更递增主版本。已发布 Tag 不覆盖、不移动。每次 dev 或正式修复进入 main，必须在更新后的 main 提交创建新的正式 Tag。

`scripts/validate-release-version.py` 接受正式版与 `-dev.N` 预发布版。`scripts/check-release-policy.py` 在 CI 构建前要求 Tag 提交等于相应 origin/main 或 origin/dev 的 tip；发布前复核归属，允许目标分支正常向前推进。正式版设为 Latest，预发布版标记 prerelease 且不设为 Latest。feature/fix 未合入的提交不能通过门禁。

Git Tag 没有“创建时分支”信息；CI 验证的是提交与目标分支的关系，不替代本地流程或用户批准。合入 dev/main，以及真实发行 Tag 的创建、推送和 Release 发布，均须先提交本次方案并取得用户明确确认，详见 AGENTS.md。

trojan-web 默认安装最高数值版本的完整正式版。`--select-version` 可交互选择，只展示该正式版及高于它的完整 dev 预发布版。比如最新正式版为 v1.2.0，只展示 v1.2.1-dev.1、v1.3.0-dev.1 等，隐藏 v1.2.0-dev.9 及更旧预发布。缺少当前安装模式/架构所需制品和 SHA256SUMS 的版本、草稿不会作为候选；管理端还要求 install.sh。显式指定历史版本保留用于回滚。

本地构建使用同一版本参数，例如 `bash scripts/build-release.sh v1.2.3`。两个项目独立编号和发布，正式管理端与二开内核必须验证版本兼容性。

dev 按版本重建：dev 的本批提交 rebase、压成一个提交进入 main 并完成正式 Tag 发布后，删除旧的本地和远端 dev，再从该正式 Tag 创建新的 dev，开始下一版本开发。分支名始终是 `dev`。删除前确认该批次已完整发布，保全所有尚未发布的工作。

历史 Tag 保留用于追溯。`v1.0.0` 及此前版本的历史合入方式不追溯改写；本技能从后续开发开始执行。
