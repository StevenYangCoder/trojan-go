#!/usr/bin/env python3
"""Tag 发布门禁：正式版来自 main，预发布版来自 dev；不创建 Tag 或 Release。"""
import argparse
import json
import os
import subprocess
import sys
from pathlib import Path
from release_version import parse_version

# git 只执行版本来源检查所需的 Git 命令，错误时拒绝发布。
def git(*args):
    result = subprocess.run(['git', *args], text=True, capture_output=True)
    if result.returncode:
        raise ValueError('无法验证发行提交：' + ' '.join(args[:2]))
    return result.stdout.strip()

# check_policy 构建前要求 Tag 正好对应目标分支 tip，发布前允许该分支正常前进。
def check_policy(version, publish=False, fetch=False):
    preview = parse_version(version)[3] is not None
    branch = 'dev' if preview else 'main'
    if fetch:
        git('fetch', '--no-tags', 'origin', '+refs/heads/'+branch+':refs/remotes/origin/'+branch)
    commit = git('rev-parse', 'refs/tags/'+version+'^{commit}')
    if commit != git('rev-parse', 'HEAD'):
        raise ValueError('必须检出本次 Tag 的确切提交，不能使用其他分支的工作树发布')
    target = git('rev-parse', 'refs/remotes/origin/'+branch)
    if publish:
        result = subprocess.run(['git','merge-base','--is-ancestor',commit,target], capture_output=True)
        allowed = result.returncode == 0
    else:
        allowed = commit == target
    if not allowed:
        raise ValueError(('预发布版只能来自 dev' if preview else '正式版只能来自 main') + '；Tag 提交不符合来源门禁')
    return {'source_branch': branch, 'prerelease': preview}

if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('version')
    parser.add_argument('--publish', action='store_true')
    parser.add_argument('--fetch', action='store_true')
    args = parser.parse_args()
    try:
        policy = check_policy(args.version, args.publish, args.fetch)
        if os.environ.get('GITHUB_OUTPUT'):
            with Path(os.environ['GITHUB_OUTPUT']).open('a') as output:
                output.write('source_branch='+policy['source_branch']+'\nprerelease='+str(policy['prerelease']).lower()+'\n')
        print(json.dumps(policy, ensure_ascii=False))
    except ValueError as error:
        sys.exit(str(error))
