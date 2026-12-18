"""Make the generated Python enums accept values they do not know.

datamodel-codegen emits each string enum as a StrEnum, which rejects a value
it does not list. This rewrites them to extend OpenStrEnum
(python/deepnoodle/mobius/_open_enum.py). Run by `make generate-py`.
"""

import re
import sys

ENUM_IMPORT = re.compile(r"^from enum import (.+)$", re.MULTILINE)


def main(path: str) -> None:
    with open(path, encoding="utf-8") as f:
        src = f.read()
    src, count = re.subn(r"\(StrEnum\):", "(OpenStrEnum):", src)
    if count == 0:
        with open(path, "w", encoding="utf-8") as f:
            f.write(src)
        return
    match = ENUM_IMPORT.search(src)
    if match is None:
        sys.exit(f"{path}: no 'from enum import' line")
    names = [n.strip() for n in match.group(1).split(",") if n.strip() != "StrEnum"]
    kept = "from enum import " + ", ".join(names) if names else ""
    src = src[: match.start()] + kept + src[match.end() :]
    # The local import goes after the third-party ones, before the first class.
    first_class = src.find("\n\n\nclass ")
    if first_class < 0:
        sys.exit(f"{path}: no class")
    src = src[:first_class] + "\n\nfrom .._open_enum import OpenStrEnum" + src[first_class:]
    with open(path, "w", encoding="utf-8") as f:
        f.write(src)


if __name__ == "__main__":
    main(sys.argv[1])
