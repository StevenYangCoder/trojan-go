# Rebase、压缩与同步参考

以下命令展示流程形状，不是可直接盲目运行的脚本。所有合入 dev/main、创建或推送发行 Tag、发布 Release 的步骤，均须先报告本次具体方案并等待用户明确确认。把示例版本、分支和提交换成已核对的实际值；先检查工作区、worktree 占用、远端状态及本次任务的授权。命令中的 `$released_dev_tip` 必须来自发布前冻结的 dev；`$release_tag` 必须是本次成功发布的正式 Tag。

## 工作分支进入 dev

```bash
git fetch origin --prune --tags
git switch --no-track -c feature-example origin/dev
# 完成开发和本地验证后：
git rebase origin/dev
git rebase -i origin/dev
# 在 todo 中将本次来源的后续提交设为 fixup/squash，保留一个清晰提交；再次验证。
# 先取得用户对本次 dev 合入的明确确认，再继续。
git switch dev
git merge --ff-only origin/dev
git merge --ff-only feature-example
# 验证 dev 后推送；推送被拒绝时重新 fetch/rebase，不能强推覆盖。
git push origin dev
git branch -d feature-example
```

开发修复使用 `fix-example`，步骤相同。正式修复从 Tag 开始：

```bash
git fetch origin --prune --tags
git switch -c fix-v2.0.0-example v2.0.0
# 修复、本地验证后，把本次修复 rebase 到最新 origin/main 并压成一个提交。
```

若来源分支有对应远端分支，目标验证与推送成功后才执行：

```bash
git push origin --delete feature-example
```

不要删除仍被 worktree 使用的分支。先在该临时 worktree 切到 detached HEAD 或正常移除工作区，再删除已合入分支。

## 整批 dev 进入 main

使用临时 detached worktree 整理发布，不额外引入长期 release 分支：

```bash
git fetch origin --prune --tags
released_dev_tip=$(git rev-parse origin/dev)
release_tag=v2.0.0
# 冻结本批 dev，直到该版本发布并完成 dev 重建。
git worktree add --detach /tmp/project-release "$released_dev_tip"
git -C /tmp/project-release rebase origin/main
git -C /tmp/project-release rebase -i origin/main
# 将本批相对 main 的提交合成一个，并在临时工作区验证。
release_commit=$(git -C /tmp/project-release rev-parse HEAD)
# 先取得用户对版本、更新内容、main 合入、Tag、发布及 dev 重建方案的明确确认。
git switch main
git merge --ff-only origin/main
git merge --ff-only "$release_commit"
git tag -a "$release_tag" -m "Release $release_tag"
git push --atomic origin main "refs/tags/$release_tag"
```

`/tmp/project-release` 是占位路径，应选择未占用的临时路径。只有完整验证并准备好版本后才更新 main；不要为技能、文档等普通开发任务擅自触发这一段。

## 正式发布后删除旧 dev，从 Tag 创建下一版本 dev

先确认正式发布验证通过、本批 dev 内容已完整进入已验证的正式提交，且没有新增的未发布工作。由于整批 Squash 会改变祖先关系，旧 dev 可能无法用 `git branch -d` 删除；下面的 `-D` 只允许用于已经核对完毕的旧版本 dev。

```bash
git fetch origin --prune --tags
test "$(git rev-parse origin/dev)" = "$released_dev_tip"
test "$(git rev-parse dev)" = "$released_dev_tip"
test "$(git rev-parse "$release_tag^{}")" = "$release_commit"
git switch main
# 先处理其他 worktree 对 dev 的占用及所有未提交改动，再删除。
git push --force-with-lease=refs/heads/dev:"$released_dev_tip" origin :refs/heads/dev
git branch -D dev
# 按用户约定真正删除并重建，而不是重置旧分支指针。
git switch --no-track -c dev "$release_tag"
test "$(git rev-parse dev)" = "$(git rev-parse "$release_tag^{}")"
# 空的期望值要求远端 dev 不存在，防止覆盖别人刚创建的下一周期 dev。
git push --set-upstream --force-with-lease=refs/heads/dev: origin dev:refs/heads/dev
```

如果删除前 lease 不匹配，停止删除，不要直接更新期望值后覆盖；先检查并保全新增工作。若删除成功而创建失败，正式 Tag 仍是确定的恢复起点，核对远端现状后继续创建，不覆盖别人已创建的新 dev。分支保护阻止删除时，先解决维护策略，不绕过保护或声称已经重建。

若旧 dev 在冻结后出现尚未发布的提交，先把这些工作保留在 feature/fix 分支，记录旧批次边界；只有保全并核对完成后，才可用实际待删除的旧 dev 提交作为精确删除 lease，不能改写已经发布的批次边界。从正式 Tag 重建 dev 后，将保留工作 rebase 到新 dev，只重放未发布的提交，再按单提交合入规则验证和集成。

仍基于旧 dev 的 feature/fix 也应先 rebase 到新 dev，再继续工作。正式 fix 单独进入 main 时，当前开发周期的 dev 通过 rebase 回流修复并保留新工作；只有 dev 自身整批发布完成后，才执行本节的删除重建流程。
