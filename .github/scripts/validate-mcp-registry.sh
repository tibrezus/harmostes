#!/usr/bin/env bash
# MCP Registry metadata gate (#1019, ADR-0026) — validate WITHOUT auth.
#
# Runs on every PR: a server.json that the Registry would reject (unknown
# fields, over-long description, illegal namespace, coordinates that don't
# match package.json's mcpName) fails here, at review time, instead of failing
# in the release job after the npm publish already landed.
#
# Same pinned + sha256-verified tool as the publish step (see
# publish-mcp-registry.sh); validate touches no network auth path.
set -euo pipefail

MCP_PUBLISHER_VERSION="${MCP_PUBLISHER_VERSION:-v1.8.23}"
MCP_PUBLISHER_SHA256="${MCP_PUBLISHER_SHA256:-d338561760933e87af6dfce4673b0b9e76d2bb7b954f8d090a9285a77a2d449c}"

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

asset="mcp-publisher_linux_amd64.tar.gz"
curl -sSL -o "$TMP/$asset" \
  "https://github.com/modelcontextprotocol/registry/releases/download/${MCP_PUBLISHER_VERSION}/${asset}"
got="$(sha256sum "$TMP/$asset" | cut -d' ' -f1)"
[ "$got" = "$MCP_PUBLISHER_SHA256" ] || { echo "::error::mcp-publisher sha256 mismatch (got $got)" >&2; exit 1; }
tar xzf "$TMP/$asset" -C "$TMP"
MP="$TMP/mcp-publisher"; chmod +x "$MP"

# the registry pins an EXACT npm version; a placeholder must be stamped to
# something semver-shaped before validation. 0.0.0 validates the SHAPE; the
# publish step stamps the real tag.
cp mcp/server.json "$TMP/server.json"
sed -i "s/__TEMPLATE_VERSION__/0.0.0/g" "$TMP/server.json"

# cross-check the identity triple: registry name == package.json mcpName ==
# the name the shim/CLI is documented under. This is the class of bug the
# Registry rejects at publish time with an ownership-verification error.
node -e '
  const fs = require("fs");
  const server = JSON.parse(fs.readFileSync(process.argv[1], "utf8"));
  const pkg = JSON.parse(fs.readFileSync(process.argv[2], "utf8"));
  if (server.name !== pkg.mcpName) {
    console.error(`name drift: server.json ${server.name} != package.json mcpName ${pkg.mcpName}`);
    process.exit(1);
  }
  // scoped names START with "@": splitting on "@" gives "" — the version
  // separator is the LAST "@", not the first.
  for (const p of server.packages || []) {
    const at = p.identifier.lastIndexOf("@");
    const pname = p.identifier.slice(0, at);
    if (pname !== pkg.name) {
      console.error(`coordinate drift: ${pname} is not the main package ${pkg.name}`);
      process.exit(1);
    }
  }
  console.log("identity triple consistent:", server.name);
' "$TMP/server.json" npm/package.json

"$MP" validate "$TMP/server.json"
echo "server.json validates against the MCP Registry schema"
