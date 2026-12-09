#!/usr/bin/env bash
# The npm bin shim's runtime contract (#1019, ADR-0026).
#
# Every host that installs the npm rail runs THIS file — it is the whole
# install surface. Three things must hold, and none of them show up in a
# static review:
#   • stdio passes through UNBUFFERED and INHERITED — an MCP stdio server behind
#     a shim that pipes/buffers is a protocol break (handshake never lands);
#   • argv reaches the binary untouched (flags like `mcp -n harmostes`);
#   • the child's exit code IS the shim's (agents gate on it);
#   • the missing-binary branch does not LIE: "not published for your platform"
#     only when the platform truly is unsupported; "not installed" when it IS
#     published but absent (partial install) — different fixes, and sending
#     an operator to a manual download when the fix is `npm i` is a trap.
#
# Run: bash scripts/tests/npm-shim.test.sh   (exit != 0 on failure)
set -euo pipefail
REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
SHIM="$REPO_ROOT/npm/shim.js"
[ -f "$SHIM" ] || { echo "TEST FAILURE: shim not found at $SHIM" >&2; exit 1; }

pass=0; fail=0
ok()  { pass=$((pass + 1)); echo "ok   $1"; }
bad() { fail=$((fail + 1)); echo "FAIL $1"; }
check() { if grep -qF "$2" <<<"$3"; then ok "$1"; else bad "$1 — expected '$2', got: $3"; fi }

HOST="$(node -p 'process.platform + "-" + process.arch')"

# ── fixture: fake node_modules with a binary for THIS host ─────────────────
T="$(mktemp -d)"
cp "$SHIM" "$T/shim.js"
PKG="$T/node_modules/@tibrezus/harmostes-$HOST/bin"
mkdir -p "$PKG"
cat > "$PKG/harmostes" <<'BIN'
#!/bin/sh
printf 'STDIN:%s\n' "$(cat)"
printf 'ARGS:%s\n' "$*"
exit 7
BIN
chmod +x "$PKG/harmostes"

# errexit is ON in this suite: a command substitution that returns non-zero
# aborts the script BEFORE `code=$?` runs — so the shim's intended non-zero
# exits (7, 127) must be captured inside a `set +e` window.
set +e
out="$(printf 'hello\n' | node "$T/shim.js" mcp -n harmostes 2>&1)"; code=$?
set -e
check "stdin reaches the binary (no buffering)" "STDIN:hello" "$out"
check "argv forwarded verbatim" "ARGS:mcp -n harmostes" "$out"
[ "$code" = "7" ] && ok "child exit code propagates (7)" || bad "exit code: got $code want 7"

# ── the supported-but-missing arm ─────────────────────────────────────────
T2="$(mktemp -d)"; cp "$SHIM" "$T2/shim.js"
set +e
out2="$(node "$T2/shim.js" version 2>&1)"; code2=$?
set -e
case "$out2" in
  *"is not installed"*) ok "supported-but-missing: says 'not installed' (fix = npm i)" ;;
  *) bad "must not claim unsupported when $HOST IS published: $out2" ;;
esac
[ "$code2" = "127" ] && ok "missing package exits 127" || bad "code $code2 want 127"

# ── the genuinely-unsupported arm ─────────────────────────────────────────
# a suffix no platform package is published for: message must say unsupported.
T3="$(mktemp -d)"
sed 's/\${process\.platform}-\${process\.arch}/${process.platform}+"-"+${process.arch}+"-quantum"/' "$SHIM" > "$T3/shim.js"
node -e '
  const src=require("fs").readFileSync(process.argv[1],"utf8");
  // patch ONLY the suffix expression; keep the rest of the shim intact
  const patched = src.replace(
    /const suffix = `\$\{process\.platform\}-\$\{process\.arch\}`;/,
    "const suffix = `${process.platform}-${process.arch}-quantum`;"
  );
  if (patched === src) { console.error("patch failed to apply"); process.exit(1); }
  require("fs").writeFileSync(process.argv[2], patched);
' "$SHIM" "$T3/shim.js"
set +e
out3="$(node "$T3/shim.js" version 2>&1)"; code3=$?
set -e
case "$out3" in
  *"no binary published for"*) ok "unsupported platform: says 'no binary published'" ;;
  *) bad "unsupported arm: $out3" ;;
esac
[ "$code3" = "127" ] && ok "unsupported exits 127" || bad "code $code3"

# ── binary PRESENT but NOT executable → honest exec error ─────────────────
# NOTE: removing the file instead would take the "not installed" arm (correct
# there) — the point of this case is a file that EXISTS and cannot be run,
# e.g. an npm install that lost the mode bit. Resolution succeeds; spawnSync
# must report the exec failure instead of a silent 0 or a generic message.
chmod 0644 "$PKG/harmostes"
set +e
out4="$(node "$T/shim.js" version 2>&1)"; code4=$?
set -e
check "unexecutable binary reported honestly" "failed to exec" "$out4"
[ "$code4" = "127" ] && ok "exec failure exits 127" || bad "code $code4"

echo "npm-shim: $pass pass, $fail fail"
[ "$fail" -gt 0 ] && exit 1 || exit 0
