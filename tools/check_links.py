#!/usr/bin/env python3
"""Check that relative Markdown links point to files that exist (offline, no network).

usage: python3 tools/check_links.py [FILE.md ...]   (default: README.md, docs/**/*.md, top-level *.md, .github)
Exit 1 if any link is broken. External links (http, mailto) and pure #anchors are skipped.
"""
import glob
import os
import re
import sys

LINK = re.compile(r'\[[^\]]*\]\(([^)\s]+)\)')


def files(args):
    if args:
        return args
    out = glob.glob('*.md') + glob.glob('docs/**/*.md', recursive=True) + glob.glob('.github/**/*.md', recursive=True)
    return sorted(set(out))


def broken_links(path):
    bad = []
    text = open(path, encoding='utf-8').read()
    text = re.sub(r'```.*?```', '', text, flags=re.S)  # links inside code blocks are examples
    for target in LINK.findall(text):
        if target.startswith(('http://', 'https://', 'mailto:', '#')):
            continue
        rel = target.split('#', 1)[0]
        if not rel:
            continue
        full = os.path.normpath(os.path.join(os.path.dirname(path), rel))
        if not os.path.exists(full):
            bad.append(target)
    return bad


def main(argv):
    total = 0
    for f in files(argv[1:]):
        for b in broken_links(f):
            print(f'{f}: broken link -> {b}')
            total += 1
    print(f'{total} broken link(s)')
    return 1 if total else 0


if __name__ == '__main__':
    sys.exit(main(sys.argv))
