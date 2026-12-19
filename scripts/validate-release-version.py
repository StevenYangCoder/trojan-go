#!/usr/bin/env python3
"""校验正式三段版本和 dev 预发布版本。"""
import sys
from release_version import parse_version

# validate 返回已验证的原始版本，供构建脚本和既有工具使用。
def validate(value):
    parse_version(value)
    return value

if __name__ == '__main__':
    try:
        if len(sys.argv) != 2:
            raise ValueError('需要提供一个完整发行版本号')
        print(validate(sys.argv[1]))
    except ValueError as error:
        sys.exit(str(error))
