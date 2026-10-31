#!/usr/bin/env bash
# Run the Foundry tests where the native solc 0.8.28 cannot be downloaded (cloud sessions: binaries.soliditylang.org
# is blocked, npm is not). Uses the OFFICIAL solcjs 0.8.28 from npm (same compiler, wasm build) behind a tiny
# CLI shim that forge calls with --use. First proven 2026-10-31: 48 passed, 1 skipped (fork test needs ALCHEMY_KEY),
# the same as the Mac. On the Mac just use plain `forge test`.
#   usage: tools/forge_cloud.sh [forge test args...]      e.g. tools/forge_cloud.sh --gas-report
set -euo pipefail
cd "$(dirname "$0")/.."
DIR="${SOLCJS_DIR:-$HOME/.cache/solcjs-0.8.28}"
export PATH="$HOME/.foundry/bin:$PATH"
command -v forge >/dev/null || { echo "forge not found (~/.foundry/bin)"; exit 1; }
if [ ! -x "$DIR/solc" ]; then
  mkdir -p "$DIR" && (cd "$DIR" && npm init -y >/dev/null 2>&1 && npm install --silent solc@0.8.28)
  cat > "$DIR/solc.js" <<'JS'
#!/usr/bin/env node
// forge -> native-solc CLI shim over the official solcjs 0.8.28
const fs = require('fs'), path = require('path');
const solc = require(path.join(__dirname, 'node_modules/solc'));
const args = process.argv.slice(2);
if (args.includes('--version')) {
  console.log('solc, the solidity compiler commandline interface');
  console.log('Version: 0.8.28+commit.7893614a.Linux.g++');
  process.exit(0);
}
const input = fs.readFileSync(0, 'utf8');
const bases = [];
for (let i = 0; i < args.length; i++) if (args[i] === '--base-path' || args[i] === '--include-path') bases.push(args[++i]);
const find = (p) => {
  for (const b of ['', ...bases]) { const f = path.resolve(b || '.', p); if (fs.existsSync(f)) return { contents: fs.readFileSync(f, 'utf8') }; }
  return { error: 'not found: ' + p };
};
process.stdout.write(solc.compile(input, { import: find }));
JS
  printf '#!/bin/sh\nexec node %s/solc.js "$@"\n' "$DIR" > "$DIR/solc" && chmod +x "$DIR/solc"
fi
node -e "const v=require('$DIR/node_modules/solc').version(); if(!v.startsWith('0.8.28+commit.7893614a')){console.error('wrong solcjs '+v);process.exit(1)}"
cd contracts && exec forge test --offline --use "$DIR/solc" "$@"
