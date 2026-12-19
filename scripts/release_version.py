"""正式版及 dev 预发布版的版本解析，不依赖第三方包。"""
import re

# parse_version 返回主、次、修订号及可选的 dev 序号。
def parse_version(value):
    match = re.fullmatch(r'v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-dev\.([1-9][0-9]*))?', value)
    if not match:
        raise ValueError('版本必须为 v1.2.3 或 v1.3.0-dev.1，不能包含构建时间或其他后缀')
    major, minor, patch, preview = match.groups()
    return int(major), int(minor), int(patch), None if preview is None else int(preview)

# version_key 按数值比较 SemVer，同一基础版本的正式版高于预发布版。
def version_key(value):
    major, minor, patch, preview = parse_version(value)
    return major, minor, patch, int(preview is None), preview or 0
