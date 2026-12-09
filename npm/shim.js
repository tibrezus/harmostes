#!/usr/bin/env node
// harmostes bin shim (main package @tibrezus/harmostes).
//
// The MCP surface must install with zero host setup (ADR-0026), so npm's
// `bin` cannot be the Go binary itself — it points here, and this shim execs
// the binary carried by the ONE platform package that matches this host. The
// platform packages are optionalDependencies gated by npm os/arch fields
// (esbuild pattern): installing pulls exactly one. stdio MCP needs the child
// wired to fd 0/1/2 unchanged, so we spawn with stdio:'inherit' and propagate
// the child's exit code — a shim that buffers or re-encodes stdio would break
// the protocol.
'use strict';
const { spawnSync } = require('child_process');
const { join } = require('path');

const suffix = `${process.platform}-${process.arch}`; // npm arch: x64 for amd64
const pkg = `@tibrezus/harmostes-${suffix}`;

function locate() {
  // require.resolve of the platform package's bin file (no `exports` map on
  // that package, so a bare subpath resolves to the file). Absolute path back
  // out of node_modules is what spawnSync needs.
  try {
    return require.resolve(`${pkg}/bin/harmostes`);
  } catch (_) {
    return null;
  }
}

const bin = locate();
if (!bin) {
  // Two distinct causes, one message that does not guess wrong: this host's
  // platform has no published package, OR it does and npm did not install it
  // (os/arch gating skipped it, a partial install, or a hand-copied main
  // package without its dependency). Saying "not supported" in the second
  // case sends the operator to a manual download when the fix is an install.
  const supported = ['linux-x64', 'linux-arm64', 'darwin-x64', 'darwin-arm64'];
  const head = supported.includes(suffix)
    ? `harmostes: the ${pkg} package is not installed.` +
      `\n  ${suffix} IS a published platform — reinstall (npm i -g` +
      ` @tibrezus/harmostes) or install the GitHub Release archive.` +
      `\n  a partial install (main without its platform dep) causes exactly this.` +
      `\n`
    : `harmostes: no binary published for ${suffix} (${pkg}).` +
      `\n  published platforms: ${supported.join(', ')}` +
      `\n  use a GitHub Release archive for your platform.` +
      `\n`;
  process.stderr.write(head);
  process.exit(127);
}

const r = spawnSync(bin, process.argv.slice(2), { stdio: 'inherit' });
if (r.error) {
  process.stderr.write(`harmostes: failed to exec ${bin}: ${r.error.message}\n`);
  process.exit(127);
}
// a signal-killed child (null status) is reported, not swallowed as 0.
if (r.signal) {
  process.stderr.write(`harmostes: child killed by ${r.signal}\n`);
  process.exit(1);
}
process.exit(r.status);
