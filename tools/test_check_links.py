#!/usr/bin/env python3
"""Offline tests for tools/check_links.py."""
import os
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import check_links  # noqa: E402


class CheckLinksTest(unittest.TestCase):
    def test_broken_and_valid_links(self):
        with tempfile.TemporaryDirectory() as d:
            os.makedirs(os.path.join(d, 'docs'))
            open(os.path.join(d, 'docs', 'real.md'), 'w').write('x')
            page = os.path.join(d, 'docs', 'page.md')
            open(page, 'w').write(
                '[ok](real.md) [ok anchor](real.md#part) [up](../docs/real.md)\n'
                '[web](https://example.com) [mail](mailto:a@b.c) [self](#top)\n'
                '[missing](nope.md) [missing2](../gone/x.md#y)\n'
                '```\n[in code](not-checked.md)\n```\n')
            self.assertEqual(check_links.broken_links(page), ['nope.md', '../gone/x.md#y'])

    def test_main_exit_code(self):
        with tempfile.TemporaryDirectory() as d:
            good = os.path.join(d, 'g.md')
            open(good, 'w').write('[a](g.md)')
            bad = os.path.join(d, 'b.md')
            open(bad, 'w').write('[a](missing.md)')
            self.assertEqual(check_links.main(['x', good]), 0)
            self.assertEqual(check_links.main(['x', bad]), 1)


if __name__ == '__main__':
    unittest.main()
