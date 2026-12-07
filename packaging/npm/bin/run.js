#!/usr/bin/env node
// Runs the meeting-codec binary for this platform. On first use it downloads
// the release archive from GitHub, checks its SHA-256 against the release's
// checksums.txt, and keeps the binary next to this file.
"use strict";
const { spawnSync, execFileSync } = require("child_process");
const crypto = require("crypto");
const fs = require("fs");
const os = require("os");
const path = require("path");

const VERSION = require("../package.json").version;
const REPO = "doluz/meeting-codec";
const OS = { darwin: "darwin", linux: "linux", win32: "windows" }[process.platform];
const ARCH = { x64: "amd64", arm64: "arm64" }[process.arch];
const EXE = process.platform === "win32" ? "mcodec.exe" : "mcodec";
const DIR = path.join(__dirname, "native");
const BIN = path.join(DIR, EXE);

async function fetchBuf(url) {
  const res = await fetch(url, { redirect: "follow" });
  if (!res.ok) throw new Error(`GET ${url}: HTTP ${res.status}`);
  return Buffer.from(await res.arrayBuffer());
}

async function ensure() {
  if (fs.existsSync(BIN)) return;
  if (!OS || !ARCH) throw new Error(`no meeting-codec build for ${process.platform}/${process.arch}`);
  const ext = OS === "windows" ? "zip" : "tar.gz";
  const name = `meeting-codec_${VERSION}_${OS}_${ARCH}.${ext}`;
  const base = `https://github.com/${REPO}/releases/download/v${VERSION}`;
  const [archive, sums] = await Promise.all([fetchBuf(`${base}/${name}`), fetchBuf(`${base}/checksums.txt`)]);
  const want = sums.toString().split("\n").map((l) => l.trim().split(/\s+/)).find((f) => f[1] === name);
  const got = crypto.createHash("sha256").update(archive).digest("hex");
  if (!want || want[0] !== got) throw new Error(`checksum mismatch for ${name}`);
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "meeting-codec-"));
  try {
    const file = path.join(tmp, name);
    fs.writeFileSync(file, archive);
    execFileSync("tar", ["-xf", file, "-C", tmp, EXE]); // bsdtar on Windows reads zip too
    fs.mkdirSync(DIR, { recursive: true });
    fs.copyFileSync(path.join(tmp, EXE), BIN);
    fs.chmodSync(BIN, 0o755);
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
}

(async () => {
  const args = process.argv.slice(2);
  try {
    await ensure();
  } catch (err) {
    console.error(`meeting-codec: ${err.message}`);
    console.error("Install another way: https://github.com/doluz/meeting-codec#install");
    process.exit(1);
  }
  if (args[0] === "--install-only") return;
  const r = spawnSync(BIN, args, { stdio: "inherit" });
  process.exit(r.status === null ? 1 : r.status);
})();
