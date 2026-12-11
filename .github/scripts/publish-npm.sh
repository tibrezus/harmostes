#!/usr/bin/env bash
# Publish the npm rail for the harmostes CLI + MCP surface (ADR-0026).
#
# Called from release.yml AFTER GoReleaser published the release assets. It
# never recompiles: it downloads the SAME tarballs the release carries, so npm
# cannot ship bytes that differ from the GitHub Release. Each asset's sha256
# is re-checked against the release's checksums.txt before packing — a
# corrupted or swapped asset stops the publish.
#
# Ordering IS the transaction: four platform packages, then the main package
# LAST. Hosts resolve the main package; it must never exist pointing at
# platform packages that are absent. Coordinates already on npm are skipped
# (npm rejects re-publish), so a retry after a partial failure converges.
#
# Gating model (verified against npm 12 locally, not copied from convention):
# platform packages declare BOTH os and arch. As optionalDependencies npm
# SKIPS a package whose os OR arch mismatches the host — the platform dep for
# a linux-x64 host with arch:[arm64] is not installed at all. os alone would
# also work (a direct install hard-enforces os and errors); arch is what makes
# darwin-vs-linux and x64-vs-arm64 pick exactly one. npm arch names are node's:
# amd64 (Go) publishes as x64 (npm).
set -euo pipefail

VER="${GITHUB_REF_NAME#v}"            # v1.12.0 → 1.12.0
TAG="${GITHUB_REF_NAME}"
REPO="${GITHUB_REPOSITORY:-tibrezus/harmostes}"
BASE_URL="${BASE_URL:-https://github.com/${REPO}/releases/download/${TAG}}"
# NPM_BIN lets the contract suite inject a stub npm; real releases use npm.
NPM_BIN="${NPM_BIN:-npm}"
# `--provenance` makes npm sign an SLSA statement built from the CI IDENTITY
# (sigstore.attest). A legacy automation token is NOT an identity, and outside
# GitHub Actions there is no OIDC identity at all — so provenance is only
# requested when the Actions OIDC identity is actually present. It is
# conditional, never a fixed flag string.
if [ -n "${PUBLISH_FLAG+set}" ] && [ -n "${PUBLISH_FLAG:-}" ]; then
  : # explicit override (contract suite)
elif [ -n "${ACTIONS_ID_TOKEN_REQUEST_URL:-}" ] && [ -z "${NPM_TOKEN:-}" ]; then
  PUBLISH_FLAG="--provenance --access public"
  echo "provenance: on (Actions OIDC identity present)"
else
  PUBLISH_FLAG="--access public"
  echo "provenance: off (no Actions OIDC identity — nothing to attest)"
fi

command -v "$NPM_BIN" >/dev/null || { echo "::error::npm is required" >&2; exit 1; }
if [ "${SKIP_AUTH:-0}" != "1" ]; then
  # Two supported auth modes, preferred in this ORDER:
  #  1. TRUSTED PUBLISHING (the current npm standard): NO long-lived credential.
  #     npm exchanges this job's GitHub OIDC identity for an automation token
  #     at publish time — which is why the npm-rail job carries
  #     `id-token: write`. Nothing to configure here; it activates when no
  #     token is present, and provenance attestations ride the same identity.
  #  2. NPM_TOKEN (legacy automation token) — used only if the operator set
  #     it, e.g. before trusted publishing is enabled on the package.
  # Requiring NPM_TOKEN (as this script did) forecloses mode 1 and keeps a
  # long-lived credential alive for no reason.
  if [ -n "${NPM_TOKEN:-}" ]; then
    echo "auth: NPM_TOKEN present (legacy automation token)"
    "$NPM_BIN" config set //registry.npmjs.org/:_authToken "${NPM_TOKEN}" >/dev/null
  else
    echo "auth: trusted publishing (GitHub OIDC — no npm credential in play)"
  fi
fi

OUT="$(mktemp -d)"
trap 'rm -rf "$OUT"' EXIT

# go-arch npm-arch  (asset names use the GO name, amd64)
pairs=(
  "linux amd64 x64"
  "linux arm64 arm64"
  "darwin amd64 x64"
  "darwin arm64 arm64"
)

echo "::group::fetch + verify release assets"
curl -sSL -o "$OUT/checksums.txt" "${BASE_URL}/harmostes_${VER}_checksums.txt"
for entry in "${pairs[@]}"; do
  read -r gos goarch npmarch <<<"$entry"
  asset="harmostes_${VER}_${gos}_${goarch}.tar.gz"
  curl -sSL -o "$OUT/$asset" "${BASE_URL}/${asset}"
  want="$(awk -v a="$asset" '$2==a{print $1}' "$OUT/checksums.txt")"
  if [ -z "$want" ]; then
    echo "::error::${asset}: no checksum line in checksums.txt — refusing" >&2; exit 1
  fi
  got="$(sha256sum "$OUT/$asset" | cut -d' ' -f1)"
  if [ "$got" != "$want" ]; then
    echo "::error::${asset}: sha256 mismatch (got $got want $want) — release asset corrupted, refusing" >&2; exit 1
  fi
  echo "ok   $asset sha256 verified"
done
echo "::endgroup::"

coordinate_exists() { # $1 name $2 version → true when that EXACT version is on npm
  # the registry answers the FULL document; matching on the version KEY (not
  # a substring) means a retry after a partial publish converges instead of
  # republishing or 403-looping.
  curl -s "https://registry.npmjs.org/$(node -e 'console.log(encodeURIComponent(process.argv[1]))' "$1")" \
    | node -e '
      let d;
      try { d = JSON.parse(require("fs").readFileSync(0, "utf8")); } catch (_) { process.exit(1); }
      const vs = d && d.versions ? Object.keys(d.versions) : [];
      process.exit(vs.includes(process.argv[1]) ? 0 : 1);
    ' "$2" 2>/dev/null
}

published=()
publish() { # $1 package dir
  local dir="$1" name ver
  # npm has no -p; node reads the manifest fields (npm itself resolves the
  # same file when publishing).
  name="$(node -p "require('${dir}/package.json').name")"
  ver="$(node -p "require('${dir}/package.json').version")"
  if coordinate_exists "$name" "$ver"; then
    echo "skip $name@$ver — already on npm (idempotent retry)"
    published+=("skip:$name@$ver")
    return 0
  fi
  # npm publish takes no -C: run it inside the package dir. The log lives in
  # $OUT (not $dir, where a stray file could ride into the tarball) and is
  # kept out of the trap's cleanup by being read BEFORE exit. npm's OWN reason
  # is the actionable half of a failure (EOTP = 2FA-locked token, 403 = the
  # account does not own the scope, ENOENT = coordinate shape) — discarding
  # stderr turns every publish failure into an unrecoverable guess.
  pub_log="$OUT/publish-$(basename "$dir").log"
  if ! (cd "$dir" && "$NPM_BIN" publish ${PUBLISH_FLAG} >"$pub_log" 2>&1); then
    echo "::error::$name@$ver failed to publish — STOPPING: main package will NOT be published" >&2
    echo "npm said:" >&2
    sed -n '1,25p' "$pub_log" >&2
    exit 1
  fi
  published+=("published:$name@$ver")
  echo "ok   $name@$ver"
}

echo "::group::platform packages (before main — main is what hosts resolve)"
for entry in "${pairs[@]}"; do
  read -r gos goarch npmarch <<<"$entry"
  asset="harmostes_${VER}_${gos}_${goarch}.tar.gz"
  dir="$OUT/platform-${gos}-${npmarch}"
  mkdir -p "$dir/bin"
  tar xzf "$OUT/$asset" -C "$dir"
  [ -f "$dir/harmostes" ] || { echo "::error::$asset has no ./harmostes at archive root" >&2; exit 1; }
  mv "$dir/harmostes" "$dir/bin/harmostes"
  chmod 755 "$dir/bin/harmostes"
  rm -f "$dir/README.md"
  printf '# harmostes (%s/%s)\n\nBinary platform package for the `@tibrezus/harmostes` npm rail (ADR-0026). The main package resolves this binary for your platform.\n' "$gos" "$npmarch" > "$dir/README.md"
  sed -e "s/__OS__/${gos}/g" -e "s/__ARCH__/${goarch}/g" \
      -e "s/__NPM_ARCH__/${npmarch}/g" -e "s/__TEMPLATE_VERSION__/${VER}/g" \
    npm/platforms/template.json > "$dir/package.json"
  publish "$dir"
done
echo "::endgroup::"

echo "::group::main package (LAST)"
mkdir -p "$OUT/main"
cp npm/shim.js npm/package.json "$OUT/main/"
[ -f README.md ] && cp README.md "$OUT/main/README.md"
node -e '
  const fs = require("fs"), p = process.argv[1];
  const j = JSON.parse(fs.readFileSync(p, "utf8"));
  j.version = process.argv[2];
  for (const k of Object.keys(j.optionalDependencies)) j.optionalDependencies[k] = process.argv[2];
  fs.writeFileSync(p, JSON.stringify(j, null, 2) + "\n");
' "$OUT/main/package.json" "$VER"
publish "$OUT/main"
echo "::endgroup::"

printf 'npm rail publish: %s\n' "${published[*]}"
