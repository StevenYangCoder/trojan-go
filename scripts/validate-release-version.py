#!/usr/bin/env python3
"""校验统一发行版本，并输出 UTC 构建时间，供两个项目的构建脚本使用。"""
import datetime
import re
import sys

# validate 校验版本段与实际存在的 UTC 日期，禁止复用旧格式构建新制品。
def validate(value):
    match = re.fullmatch(r'v(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.([0-9]{14})', value)
    if not match:
        raise ValueError('版本必须为 v主版本.次版本.修订号.YYYYMMDDHHmmss，例如 v0.2.1.20260413125912（UTC）')
    stamp = datetime.datetime.strptime(match.group(1), '%Y%m%d%H%M%S')
    return stamp.strftime('%Y-%m-%dT%H:%M:%SZ')

if __name__ == '__main__':
    try:
        if len(sys.argv) != 2:
            raise ValueError('需要提供一个完整发行版本号')
        print(validate(sys.argv[1]))
    except ValueError as error:
        sys.exit(str(error))
