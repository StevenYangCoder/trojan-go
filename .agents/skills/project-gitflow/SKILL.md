---
name: project-gitflow
description: 执行本项目的 feature/dev/main 开发、fix 修复、rebase 压缩合入及分支限定发布流程；涉及新需求、缺陷修复、Git 合入、Tag 或 GitHub Release 时使用。
---

# 项目 Gitflow

本技能适用于 trojan-go 和 trojan-web。本项目的分支命名和合入规则优先于通用 Git 工作流；feature/fix 分支不使用额外的 `codex/` 前缀。

## 分支与来源

| 工作 | 起点 | 分支名 | 合入目标 | 可发布版本 |
| --- | --- | --- | --- | --- |
| 稳定版本 | 已验证的 dev 或正式版 fix | main | — | 仅正式版 |
| 开发集成 | 已验证的 feature 或开发 fix | dev | main | 仅预发布版 |
| 新需求 | 最新 origin/dev | feature-xxx | dev | 禁止发布，仅开发和本地验证 |
| 开发缺陷 | 最新 origin/dev | fix-xxx | dev | 禁止发布 |
| 正式版缺陷 | 明确的正式版 Tag，例如 v2.0.0 | fix-v2.0.0-xxx | main，之后回流 dev | 禁止在 fix 上发布 |

`xxx` 使用简短的功能或问题描述。正式版 fix 必须包含完整来源 Tag；不要将从 dev 切出的修复命名成 `fix-v2.0.0-xxx`，也不要从当前 main 随意切分支代替指定 Tag。

## 通用合入约束

- 所有合入均先把来源提交 rebase 到最新目标分支，再把本次待合入的多个提交压成一个，最后用 fast-forward 更新目标。禁止创建 merge commit；不要把 GitHub 的普通 Merge 按钮当作 rebase。
- 压缩范围只包含本次来源相对目标新增的提交，不重写目标已有的无关历史。来源只有一个提交时直接保留，必要时整理其说明。
- 在工作分支完成本地验证，rebase/压缩后再次验证；合入后还要验证目标分支。任何验证失败都不删除工作分支、不宣布完成或发布。
- 不直接在 main/dev 开发。文档、技能、构建配置等仓库改动也经过 feature/fix；不要因改动小而绕过流程。
- 保留用户未提交的改动；需要隔离时使用独立 worktree。开始前 fetch，检查工作区及远端变化，不盲目 reset、覆盖或删除其他人的工作。
- 正常合入使用普通快进 push。确需重写工作分支或按下文同步 dev 时，核对远端期望提交并使用带明确期望值的 `--force-with-lease`；禁止强推 main、使用无条件 `--force`、覆盖或移动已发布 Tag。
- 技能描述流程，不额外授予发布、部署或其他外部操作权限；用户当前任务已授权的步骤直接完成，不重复询问。

## 新需求与 dev 缺陷

1. 从最新 `origin/dev` 创建 `feature-xxx`，或为开发缺陷创建 `fix-xxx`。
2. 开发并在本地执行与改动相关的测试。feature 阶段只开发及本地验证，不发布制品、创建发行 Tag 或部署。
3. rebase 到最新 `origin/dev`，把本次来源提交压缩成一个，解决冲突后再次验证。
4. 将这一提交快进合入 dev，验证 dev，再按当前任务授权推送 dev。
5. 目标验证和必要推送成功后，删除本次 feature/fix 的本地分支；若创建过同名远端工作分支，也在合入确认后删除。未创建的远端分支不用尝试删除。
6. dev 集成验证通过不等于自动发布；只有要求发版时才按预发布规则执行。

## dev → main 与正式发布

1. 记录本次准备发布的 dev 精确提交 `released_dev_tip`，以及 fetch 时远端 dev 的提交；不要在发布途中无意带入新增工作。
2. 在隔离的 detached worktree 中整理这批 dev 提交：rebase 到最新 `origin/main`，把相对 main 的整批提交压成一个。不得先压缩或重写共享 main。
3. 验证整理后的结果，确认预期发布的内容完整。若 main 或 dev 已变化，先重新核对范围，再决定重做，不盲目覆盖。
4. 将该单一提交快进合入 main。**本次 main 更新必须有新的正式版 Tag，且 Tag 指向更新后的 main 提交。** 在准备好版本号、验证结果和 Tag 之前，不推送一个没有版本 Tag 的新 main。
5. main 与 Tag 尽量以同一次原子 push 提交；再从该 Tag 构建并发布正式 GitHub Release。main 只能发布正式版，不能发布预发布版。
6. 发布完成后同步 dev，避免下次重复引入已压缩的整批提交。若 dev 仍停在 `released_dev_tip`，使其基于新的 main；若 dev 又有新提交，只把 `released_dev_tip` 之后尚未发布的提交 rebase 到新 main。保留所有尚未发布的工作，验证 dev 后再以明确 lease 更新远端。

main 每次新合入，包括正式缺陷修复，都必须在同一发布操作中对应正式版 Tag。准备改动或写入本技能本身不代表要求立刻发布。

## 正式版本缺陷

1. 确认用户报告的问题对应哪个正式 Tag，例如 `v2.0.0`；验证 Tag 存在且属于正式发布历史。
2. **从该 Tag** 创建 `fix-v2.0.0-xxx`。先验证问题，再完成修复和本地回归。
3. 将修复 rebase 到最新 main，并把本次修复压成一个提交；验证后快进合入 main，为更新后的 main 创建新的正式 Tag，例如当前版本为 `v2.0.0` 时发布 `v2.0.1`。
4. 正式 Release 只能从 main 的新 Tag 发布，不能从 fix 分支发布，也不能复用旧 Tag。
5. 将 main 修复通过 rebase 同步回 dev，保留 dev 未发布的新工作并再次验证，防止后续发布带回旧 bug。验证和必要推送成功后删除修复分支。
6. 从旧 Tag 修复不等于把 main 回退到旧版本。若 main 已进入新大版本，而任务要求维护旧发行线，先明确维护策略；本约定没有默认授权创建额外维护分支或回退 main。

## 版本与 GitHub Release

- main 正式版：`v主版本.次版本.修订号`，例如 `v2.0.1`；`prerelease=false`，可以成为 Latest。
- dev 预发布：使用独立于正式版的标签，默认 `v2.1.0-dev.1`，随后 `.2`、`.3`；`prerelease=true`，不能覆盖正式版或成为正式 Latest。
- feature/fix 分支禁止任何版本发布。Tag 本身不记录来源分支，不得仅凭 Tag 名就认定来源正确；打 Tag 前核对实际来源、目标提交和远端 main/dev。
- Tag、Release 名称和制品内版本一致。只在对应来源通过验证后打 Tag；预发布验证通过后也要在 main 的实际发行提交创建新的正式 Tag，不移动预发布 Tag 充当正式版。
- 发布前检查工作流是否同时校验来源、版本格式和 Release 类型。**当前仓库发布校验器只接受三段正式版本，现有 Tag 工作流一律创建正式 Release；dev 预发布前必须先适配并验证校验器与 CI 门禁，不能直接沿用现有流程。**
- trojan-web 当前安装器允许从非草稿 Release 中选择预发布版。开放 dev 预发布前，应明确并落实正式安装入口的版本选择策略，避免 main 安装入口误升级到 dev；安装器策略未适配前不要发布新的 dev 预发布制品。
- 两个项目独立执行本技能。管理端依赖二开内核时先验证兼容性，正式管理端固定或选择对应正式内核；不要让正式版隐式依赖仅在 dev 发布的内核。

## 操作参考与交付

需要 rebase、压缩、删除分支或同步 dev 的命令时，读取 [references/operations.md](references/operations.md)。版本说明见 [docs/versioning.md](../../../docs/versioning.md)。

完成后说明来源/目标分支、验证结果、合入后的单一提交、工作分支是否删除；若实际发版，再报告 Tag、Release 类型和链接。未执行的发布或部署不能声称已完成。
