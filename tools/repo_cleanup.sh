#!/usr/bin/env bash
# One-time repo cleanup (2026-12-14). Run on the Mac from the repo root:
#   ./tools/repo_cleanup.sh          # dry run: only prints what it would do
#   ./tools/repo_cleanup.sh --go     # does it
# 1 tags the 3 unmerged experiment branches as archive/<name>
# 2 fast-forwards main to the work branch (fails safely if not a fast-forward)
# 3 deletes every other remote branch, but ONLY if its commits are inside main or an archive tag
set -euo pipefail
WORK=claude/confident-allen-p5vts2
ARCHIVE=(claude/gifted-faraday-ihkn20 claude/happy-mccarthy-4drjk5 claude/funny-ramanujan-rgo7y4)
GO=0; [ "${1:-}" = "--go" ] && GO=1
run() { echo "+ $*"; [ $GO -eq 1 ] && "$@" || true; }

git fetch origin --prune --tags
for b in "${ARCHIVE[@]}"; do
  t="archive/${b#claude/}"
  git rev-parse -q --verify "refs/tags/$t" >/dev/null || run git tag -a "$t" "origin/$b" -m "archive of $b (unmerged experiment)"
done
run git push origin 'refs/tags/archive/*'

git merge-base --is-ancestor origin/main "origin/$WORK" || { echo "main is not behind $WORK: stop"; exit 1; }
run git push origin "origin/$WORK:refs/heads/main"

for b in $(git for-each-ref --format='%(refname:strip=3)' refs/remotes/origin | grep -vx -e main -e HEAD); do
  keep=0
  git merge-base --is-ancestor "origin/$b" "origin/$WORK" && keep=1
  for a in "${ARCHIVE[@]}"; do [ "$b" = "$a" ] && keep=1; done
  [ $keep -eq 1 ] && run git push origin --delete "$b" || echo "SKIP $b (has commits not in main)"
done
[ $GO -eq 0 ] && echo "dry run only. Re-run with --go"
if [ $GO -eq 1 ]; then git checkout -q main && git pull -q --ff-only origin main; fi
