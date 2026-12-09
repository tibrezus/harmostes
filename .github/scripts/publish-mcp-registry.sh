#!/usr/bin/env bash
# Publish the MCP Registry listing (#1019, ADR-0026).
#
# The Registry hosts METADATA, not artifacts: server.json points at the npm
# coordinates publish-npm.sh just published, so this runs strictly AFTER them
# (release.yml orders the steps). Publishing before npm = a listing that 404s
# for every host that follows it.
#
# Tool pinning follows the Registry's CI guidance: pin mcp-publisher to a
# release and verify its bytes — never download releases/latest. The sha256
# below is the pinned artifact's hash; a rotation is a deliberate edit (bump
# MCP_PUBLISHER_VERSION + recompute), reviewed like any dependency bump.
set -euo pipefail

MCP_PUBLISHER_VERSION="${MCP_PUBLISHER_VERSION:-v1.8.23}"
MCP_PUBLISHER_SHA256="${MCP_PUBLISHER_SHA256:-d338561760933e87af6dfce4673b0b9e76d2bb7b954f8d090a9285a77a2d449c}"
VER="${GITHUB_REF_NAME#v}"

# Auth: this runs inside the release job, which holds the Actions OIDC
# identity. mcp-publisher exchanges it directly (`login github-oidc` reads
# ACTIONS_ID_TOKEN_REQUEST_URL/TOKEN that GitHub injects) — NO long-lived
# MCP token secret. Verified against the tool itself: `publish` takes only
# a server.json path (NO --token flag exists), and it refuses without a
# prior login.

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

# --- pin + verify the publisher binary --------------------------------------
asset="mcp-publisher_linux_amd64.tar.gz"
curl -sSL -o "$TMP/$asset" \
  "https://github.com/modelcontextprotocol/registry/releases/download/${MCP_PUBLISHER_VERSION}/${asset}"
want="$MCP_PUBLISHER_SHA256"
got="$(sha256sum "$TMP/$asset" | cut -d' ' -f1)"
[ "$got" = "$want" ] || { echo "::error::mcp-publisher $MCP_PUBLISHER_VERSION sha256 mismatch (got $got)" >&2; exit 1; }
tar xzf "$TMP/$asset" -C "$TMP"
MP="$TMP/mcp-publisher"
chmod +x "$MP"
"$MP" --version 2>/dev/null || echo "mcp-publisher $MCP_PUBLISHER_VERSION (version subcommand n/a)"

# --- stamp the version into server.json -------------------------------------
# The Registry pins coordinates to an EXACT npm version. The committed file
# carries __TEMPLATE_VERSION__ so it stays reviewable and single-source (the
# tag IS the version); the stamp happens on the copy that gets published.
if ! grep -q "__TEMPLATE_VERSION__" mcp/server.json; then
  echo "::error::mcp/server.json lost its version placeholder — refusing" >&2; exit 1
fi
sed "s/__TEMPLATE_VERSION__/$VER/g" mcp/server.json > "$TMP/server.json"
if grep -q "__TEMPLATE_VERSION__" "$TMP/server.json"; then
  echo "::error::version placeholder not stamped" >&2; exit 1
fi
grep -q "@tibrezus/harmostes@${VER}" "$TMP/server.json" || {
  echo "::error::npm coordinate missing this version" >&2; exit 1; }
# the placeholder must be GONE and the coordinates must name THIS version
grep -q "__TEMPLATE_VERSION__" "$TMP/server.json" && { echo "::error::version placeholder not stamped" >&2; exit 1; }
grep -q "@tibrezus/harmostes@${VER}" "$TMP/server.json" || { echo "::error::npm coordinate missing version" >&2; exit 1; }

# --- publish ---------------------------------------------------------------
# GitHub-token auth grants the io.github.<username>/* namespace; the org
# namespace needs Owner + read:org on the token. Our name is the personal
# namespace form, matching package.json's mcpName exactly (the registry
# cross-checks them — a mismatch is a validation failure, not a warning).
# login, then publish. The positional is the server.json path (NOT --path).
cd "$TMP"
"$MP" login github-oidc 2>&1 | tee "$TMP/login.log"
"$MP" publish server.json 2>&1 | tee "$TMP/publish.log"
grep -qiE "published|success|already|updated" "$TMP/publish.log" || {
  echo "::error::mcp-publisher did not report success" >&2; exit 1
}
echo "MCP Registry listing published: io.github.tibrezus/harmostes@${VER}"
