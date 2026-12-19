# Rebase、压缩与同步参考

以下命令展示流程形状，不是可直接盲目运行的脚本。把示例版本、分支和提交换成已核对的实际值；先检查工作区、worktree 占用、远端状态及本次任务的授权。命令中的 `$released_dev_tip` 和 `$expected_dev` 必须来自发布前的记录。

## 工作分支进入 dev

```bash
git fetch origin
git switch --no-track -c feature-example origin/dev
# 完成开发和本地验证后：
git rebase origin/dev
git rebase -i origin/dev
# 在 todo 中将本次来源的后续提交设为 fixup/squash，保留一个清晰提交；再次验证。
git switch dev
git merge --ff-only origin/dev
git merge --ff-only feature-example
# 验证 dev 后推送；推送被拒绝时重新 fetch/rebase，不能强推覆盖。
git push origin dev
git branch -d feature-example
```

开发修复使用 `fix-example`，步骤相同。正式修复从 Tag 开始：

```bash
git fetch origin --tags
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
git fetch origin
released_dev_tip=$(git rev-parse origin/dev)
expected_dev=$released_dev_tip
git worktree add --detach /tmp/project-release "$released_dev_tip"
git -C /tmp/project-release rebase origin/main
git -C /tmp/project-release rebase -i origin/main
# 将本批相对 main 的提交合成一个，并在临时工作区验证。
release_commit=$(git -C /tmp/project-release rev-parse HEAD)
git switch main
git merge --ff-only origin/main
git merge --ff-only "$release_commit"
git tag -a v2.0.0 -m 'Release v2.0.0'
git push --atomic origin main refs/tags/v2.0.0
```

`/tmp/project-release` 是占位路径，应选择未占用的临时路径。只有完整验证并准备好版本后才更新 main；不要为技能、文档等普通开发任务擅自触发这一段。

## main 发布后的 dev 对齐

dev → main 整批压缩后，不能假定 dev 能直接快进到 main，也不能再次合并整批已发布提交。

```bash
git fetch origin
git switch dev
git merge --ff-only origin/dev
git merge-base --is-ancestor "$released_dev_tip" dev
git rebase --onto origin/main "$released_dev_tip" dev
# 验证：已发布内容来自 main，尚未发布的新提交仍保留。
# expected_dev 必须匹配本次已核对的远端状态；若远端变化，先重新检查并重放新工作。
git push --force-with-lease=refs/heads/dev:"$expected_dev" origin dev
```

如果发布期间远端 dev 新增了提交，先 fetch 并检查这批提交确实是 `released_dev_tip` 的后代，再将它们纳入本地 dev，记录新的远端期望值并重放。租约失败时停止覆盖操作，重新检查；不能改用 `--force` 或丢弃新提交来让命令通过。

main 上单独增加正式修复时，已对齐的 dev 可直接 `git rebase origin/main` 重放尚未发布的工作；验证后同样使用明确 lease 更新发生重写的 dev。
