#!/usr/bin/env python3
"""校验两个项目统一使用的三段发行版本号。"""
import re
import sys

# validate 只接受 v主版本.次版本.修订号，不包含时间戳或其他后缀。
def validate(value):
    if not re.fullmatch(r'v(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)', value):
        raise ValueError('版本必须为 v主版本.次版本.修订号，例如 v0.2.0')
    return value

if __name__ == '__main__':
    try:
        if len(sys.argv) != 2:
            raise ValueError('需要提供一个完整发行版本号')
        print(validate(sys.argv[1]))
    except ValueError as error:
        sys.exit(str(error))
