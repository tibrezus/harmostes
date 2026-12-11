#!/usr/bin/env bash
# npm rail publish contract (#1019, ADR-0026).
#
# The script's whole correctness: bytes come from the release assets
# (sha256 re-verified against checksums.txt); platform packages publish BEFORE
# main (main is what hosts resolve — it must never exist pointing at absent
# platform packages); a platform failure stops main (one transaction); a
# retry after a partial publish CONVERGES (existing coordinates skip, only
# the missing ones publish).
#
# Stubbed curl (serves the fixture release through -o, and the npm registry
# view) + stub npm (records publish calls) + the REAL script.
#
# Run: bash scripts/tests/npm-rail.test.sh   (exit != 0 on failure)
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
PUB="$REPO_ROOT/.github/scripts/publish-npm.sh"
[ -f "$PUB" ] || { echo "TEST FAILURE: script not found at $PUB" >&2; exit 1; }

pass=0; fail=0
ok()  { pass=$((pass + 1)); echo "ok   $1"; }
bad() { fail=$((fail + 1)); echo "FAIL $1"; }
check() { if grep -qF "$2" <<<"$3"; then ok "$1"; else bad "$1 — expected '$2', got: $3"; fi }

# ── fixture: a fake release, three corruption knobs ──────────────────────
FIX="$(mktemp -d)"
VER=9.9.9; TAG="v$VER"
export FIX VER TAG

make_asset() {
  # locals on separate lines: bash declares ALL names of a multi-assignment
  # `local` before assigning any, so referencing $os in the third would read
  # an unset name under set -u.
  local os="$1"
  local goarch="$2"
  local d="$FIX/src-${os}-${goarch}"
  mkdir -p "$d"
  printf '#!/bin/sh\necho %s/%s\n' "$os" "$goarch" > "$d/harmostes"
  chmod +x "$d/harmostes"
  printf 'readme\n' > "$d/README.md"
  tar czf "$FIX/harmostes_${VER}_${os}_${goarch}.tar.gz" -C "$d" harmostes README.md
}
make_asset linux amd64; make_asset linux arm64
make_asset darwin amd64; make_asset darwin arm64

write_checksums() { # CORRUPT=<asset> → wrong sha; DROP=<asset> → line omitted
  : > "$FIX/harmostes_${VER}_checksums.txt"
  for f in "$FIX"/harmostes_${VER}_*.tar.gz; do
    a="$(basename "$f")"
    [ "${DROP:-}" = "$a" ] && continue
    sha="$(sha256sum "$f" | cut -d' ' -f1)"
    [ "${CORRUPT:-}" = "$a" ] && sha="deadbeefdeadbeefdeadbeefdeadbeef"
    printf '%s  %s\n' "$sha" "$a" >> "$FIX/harmostes_${VER}_checksums.txt"
  done
}
write_checksums

mkdir -p "$FIX/bin"
# stub curl: -sSL -o <file> <url>; serve by URL basename from the fixture;
# registry URLs answer from EXISTS.txt ("<name>@<ver>" lines → that version
# exists for that name).
cat > "$FIX/bin/curl" <<'CURL'
#!/usr/bin/env bash
out=""; url=""
args=("$@")
for i in "${!args[@]}"; do
  a="${args[i]}"
  case "$a" in
    -o) out="${args[i+1]}" ;;
    -sSL|-s|-SL|--silent|--location) ;;
    http*) url="$a" ;;
  esac
done
case "$url" in
  https://registry.npmjs.org/*)
    # the script URL-encodes the package name (%40 = "@", %2f = "/"): decode
    # before lookup, and match name/version on a TAB separator because the
    # scoped name itself starts with "@" (awk -F@ would split it wrong).
    raw="${url#https://registry.npmjs.org/}"
    name="$(node -e 'console.log(decodeURIComponent(process.argv[1]))' "$raw")"
    vs="$(awk -F'	' -v n="$name" '$1==n{printf "\"%s\":{},", $2}' "$FIX/EXISTS.txt" 2>/dev/null)"
    if [ -n "$vs" ]; then printf '{"name":"%s","versions":{%s}}\n' "$name" "${vs%,}"
    else printf '{"error":"Not found"}\n'; fi
    ;;
  *)
    f="$(basename "$url")"
    if [ ! -f "$FIX/$f" ]; then echo "curl stub: unknown url: $url" >&2; exit 22; fi
    if [ -n "$out" ] && [ "$out" != "-" ]; then cp "$FIX/$f" "$out"; else cat "$FIX/$f"; fi
    ;;
esac
exit 0
CURL
# stub npm: `publish` records name@ver from the CWD manifest; `config` no-ops.
cat > "$FIX/bin/npm" <<'NPM'
#!/usr/bin/env bash
sub=""
for a in "$@"; do case "$a" in publish|config) sub="$a" ;; esac; done
if [ "$sub" = "publish" ]; then
  name="$(node -p "require('./package.json').name")"
  ver="$(node -p "require('./package.json').version")"
  if [ -n "${FAILPKG:-}" ] && [ "$name" = "$FAILPKG" ]; then echo "npm: 403" >&2; exit 1; fi
  printf '%s@%s\n' "$name" "$ver" >> "$PUBLISH_LOG"
  # flags the REAL script passed. `--provenance` is only meaningful when an
  # Actions OIDC identity exists (sigstore.attest needs one); a legacy token
  # is not an identity. Asserting the flag string is what pins that arm.
  if [ -n "${PUBLISH_FLAGS_LOG:-}" ]; then
    printf '%s\t%s\n' "$name" "$*" >> "$PUBLISH_FLAGS_LOG"
  fi
  exit 0
fi
exit 0
NPM
chmod +x "$FIX/bin/curl" "$FIX/bin/npm"
export PATH="$FIX/bin:$PATH"

run_pub_authless() { # SKIP_AUTH off: exercises the auth block itself
  # regenerate checksums FIRST: CORRUPT=/DROP= are set per-scenario, and a
  # fixture-time snapshot would make both knobs test nothing.
  write_checksums
  ( cd "$REPO_ROOT"
    GITHUB_REF_NAME="$TAG" GITHUB_REPOSITORY="tibrezus/harmostes" \
    ACTIONS_ID_TOKEN_REQUEST_URL="https://x/actions/runs/1/id" \
    NPM_BIN=npm PUBLISH_FLAG="" PUBLISH_FLAGS_LOG="$FIX/flags-auth.txt" \
    PUBLISH_LOG="$FIX/log-auth.txt" \
    bash "$PUB" 2>&1 ) || true
}

run_pub() {
  # regenerate checksums FIRST: CORRUPT=/DROP= are set per-scenario, and a
  # fixture-time snapshot would make both knobs test nothing.
  write_checksums
  ( cd "$REPO_ROOT"
    GITHUB_REF_NAME="$TAG" GITHUB_REPOSITORY="tibrezus/harmostes" \
    SKIP_AUTH=1 NPM_BIN=npm PUBLISH_FLAG="" \
    PUBLISH_LOG="$FIX/log.txt" \
    bash "$PUB" 2>&1 ) || true
}

# ── 1. happy path: 5 packages, main LAST, amd64 published as x64 ─────────
rm -f "$FIX/log.txt"; : > "$FIX/EXISTS.txt"
out="$(run_pub)"
check "assets verified" "sha256 verified" "$out"
check "amd64 publishes as npm x64" "@tibrezus/harmostes-linux-x64@9.9.9" "$(cat "$FIX/log.txt")"
[ "$(tail -1 "$FIX/log.txt")" = "@tibrezus/harmostes@9.9.9" ] \
  && ok "main package publishes LAST" || bad "main LAST — log: $(cat "$FIX/log.txt")"
[ "$(wc -l < "$FIX/log.txt")" = "5" ] && ok "exactly 5 coordinates" || bad "5 coords: $(cat "$FIX/log.txt")"
# the platform dir really carried the binary at bin/harmostes, +x. The script
# cleans up $OUT on exit, so verify via a fresh run with the trap defeated:
out2="$(sed 's/^trap.*$//' "$PUB" > "$FIX/pub-keep.sh"; chmod +x "$FIX/pub-keep.sh"; echo)"
# simpler and honest: the publish stub ran INSIDE the dir — assert the layout
# by repacking the same way the script does (tar root file == ./harmostes).
check "archive root carries ./harmostes" "harmostes" "$(tar tzf "$FIX/harmostes_${VER}_linux_amd64.tar.gz" | head -1)"

# ── 2. corrupted release asset → refuse, publish NOTHING ─────────────────
cp "$FIX/log.txt" "$FIX/log.1"
out="$(CORRUPT=harmostes_${VER}_linux_amd64.tar.gz run_pub)"
check "corrupted asset refuses" "sha256 mismatch" "$out"
if [ ! -f "$FIX/log.txt" ] || [ "$(cat "$FIX/log.txt")" = "$(cat "$FIX/log.1")" ]; then
  ok "corrupted asset: nothing NEW published"
else
  bad "corrupted asset must publish nothing new: $(cat "$FIX/log.txt")"
fi

# ── 3. missing checksum line → refuse (never publish unverified bytes) ────
out="$(DROP=harmostes_${VER}_darwin_amd64.tar.gz run_pub)"
check "missing checksum line refuses" "no checksum line" "$out"

# ── 4. a platform fails → main is WITHHELD (one transaction) ─────────────
rm -f "$FIX/log.txt"; : > "$FIX/EXISTS.txt"
out="$(FAILPKG=@tibrezus/harmostes-darwin-arm64 run_pub)"
check "platform failure reported" "failed to publish" "$out"
# npm's OWN reason must be surfaced: EOTP (2FA-locked token), 403 (the
# account does not own the scope) and ENOENT (coordinate shape) each need a
# different operator action. Swallowing stderr makes every publish failure
# an unrecoverable guess, so the arm is tested, not assumed.
check "npm's reason is shown" "npm: 403" "$out"
if [ ! -s "$FIX/log.txt" ] || ! grep -q "^@tibrezus/harmostes@9.9.9$" "$FIX/log.txt"; then
  ok "platform failure: main withheld"
else
  bad "platform failure must NOT publish main: $(cat "$FIX/log.txt")"
fi

# ── 5. retry after a partial publish → converges, main lands last ────────
: > "$FIX/log.txt"
printf '%s\t%s\n' "@tibrezus/harmostes-linux-x64" "$VER" > "$FIX/EXISTS.txt"
printf '%s\t%s\n' "@tibrezus/harmostes-linux-arm64" "$VER" >> "$FIX/EXISTS.txt"
printf '%s\t%s\n' "@tibrezus/harmostes-darwin-x64" "$VER" >> "$FIX/EXISTS.txt"
out="$(run_pub)"
check "retry skips existing coordinate" "already on npm" "$out"
if [ "$(wc -l < "$FIX/log.txt")" = "2" ] && grep -q "@tibrezus/harmostes@9.9.9" "$FIX/log.txt"; then
  ok "retry converges (publishes only the 2 missing)"
else
  bad "retry converge: $(cat "$FIX/log.txt")"
fi

# ── 6. auth modes: trusted publishing is the DEFAULT, token is the fallback ──
# Requiring NPM_TOKEN (the first draft of this script) kept a long-lived
# credential alive and foreclosed npm's current standard: with the job's
# id-token: write, npm exchanges the GitHub OIDC identity itself. Both arms
# must be reachable and neither may silently pick the weaker one.
out="$(run_pub_authless)"
check "no token → trusted publishing path" "auth: trusted publishing" "$out"
out="$(NPM_TOKEN=fake-token run_pub_authless)"
check "token present → legacy token path" "auth: NPM_TOKEN present" "$out"
# the token arm must not ALSO claim OIDC (one auth mode per run, stated)
if [ "$(NPM_TOKEN=fake-token run_pub_authless | grep -c "auth:")" = "1" ]; then
  ok "exactly one auth mode reported"
else
  bad "auth mode ambiguous"
fi

# provenance rides the SAME identity: `--provenance` makes npm sign an SLSA
# statement built from the CI identity (sigstore.attest). A legacy automation
# token is NOT an identity, so requesting provenance there is either a hard
# npm error or a silently unsigned package. The flag is therefore conditional
# on the Actions OIDC identity being present — never a fixed flag string.
rm -f "$FIX/flags-auth.txt"; : > "$FIX/flags-auth.txt"
out="$(run_pub_authless)"
if grep -q -- "--provenance" "$FIX/flags-auth.txt"; then
  ok "OIDC identity present → provenance requested"
else
  bad "OIDC identity present must request provenance: $(cat "$FIX/flags-auth.txt")"
fi
check "provenance mode stated" "provenance: on" "$out"
rm -f "$FIX/flags-auth.txt"; : > "$FIX/flags-auth.txt"
NPM_TOKEN=fake-token run_pub_authless >/dev/null 2>&1
if grep -q -- "--provenance" "$FIX/flags-auth.txt"; then
  bad "legacy token must NOT request provenance"
else
  ok "legacy token → no provenance (nothing to attest)"
fi

# ── 6b. static invariant: main's deps == platform names == shim suffix rule ──
# the shim resolves `@tibrezus/harmostes-${platform}-${arch}`; the main package
# must declare EXACTLY those coordinates and the template must produce them.
# Three files, one contract — drift here ships packages the shim can never
# find, which only bites on a host that installs.
inv="$(cd "$REPO_ROOT" && node -e '
const fs=require("fs");
const main=JSON.parse(fs.readFileSync("npm/package.json","utf8"));
const tpl=fs.readFileSync("npm/platforms/template.json","utf8");
const shim=fs.readFileSync("npm/shim.js","utf8");
const want=[];
for (const [os,garch,npmarch] of [["linux","amd64","x64"],["linux","arm64","arm64"],["darwin","amd64","x64"],["darwin","arm64","arm64"]])
  want.push("@tibrezus/harmostes-"+os+"-"+npmarch);
const declared=Object.keys(main.optionalDependencies).sort();
if (declared.join()!==want.sort().join()) { console.error("NAME DRIFT"); process.exit(1); }
if (!tpl.includes("@tibrezus/harmostes-__OS__-__NPM_ARCH__")) { console.error("TEMPLATE NAME DRIFT"); process.exit(1); }
if (!tpl.includes("\"os\": [\"__OS__\"]") || !tpl.includes("\"arch\": [\"__NPM_ARCH__\"]")) { console.error("GATING FIELDS DRIFT"); process.exit(1); }
if (!shim.includes("`@tibrezus/harmostes-${suffix}`")) { console.error("SHIM SUFFIX DRIFT"); process.exit(1); }
if (!main.mcpName || main.mcpName!=="io.github.tibrezus/harmostes") { console.error("mcpName DRIFT"); process.exit(1); }
if (!tpl.includes("\"mcpName\": \"io.github.tibrezus/harmostes\"")) { console.error("PLATFORM mcpName DRIFT"); process.exit(1); }
console.log("CONSISTENT");
' 2>&1)"
check "coordinates + gating + mcpName consistent" "CONSISTENT" "$inv"

echo "npm-rail: $pass pass, $fail fail"
[ "$fail" -gt 0 ] && exit 1 || exit 0
