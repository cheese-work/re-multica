// @vitest-environment node
import { createHash } from "node:crypto";
import { mkdtempSync, writeFileSync, readFileSync, existsSync, unlinkSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { spawnSync } from "node:child_process";
import { describe, expect, it } from "vitest";
import { serverPackageCommand } from "./server-package";
const pkg = {
 installer_url: "https://files.example.test/install.sh", installer_sha256: "a".repeat(64),
 package_url: "https://files.example.test/runtime.tar.gz", package_sha256: "b".repeat(64),
 server_url: "https://api.example.test", app_url: "https://app.example.test",
 gateway_url: "https://gateway.example.test",
};
describe("server package command", () => {
 it("checks the installer digest before sudo and includes all six arguments", () => {
  const cmd = serverPackageCommand(pkg, "workspace-test");
  expect(cmd).toContain("sha256sum -c");
  expect(cmd).toContain("sudo bash");
  expect(cmd!.indexOf("sha256sum -c")).toBeLessThan(cmd!.indexOf("sudo bash"));
  for (const flag of ["--package", "--sha256", "--server-url", "--app-url", "--gateway-url", "--workspace"]) expect(cmd).toContain(flag);
  expect(cmd).toContain(pkg.installer_sha256);
  expect(cmd).toContain(pkg.package_sha256);
 });
 it("fails closed on missing, malformed or incomplete package data", () => {
  for (const value of [null, {}, {...pkg, installer_sha256: ""}, {...pkg, package_url: "http://files.example.test/a"}, {...pkg, gateway_url: ""}])
    expect(serverPackageCommand(value, "workspace-test")).toBeNull();
 });
 it("quotes shell input and refuses URL credentials", () => {
  expect(serverPackageCommand({...pkg, server_url: "https://name:secret@example.test"}, "ws")).toBeNull();
  expect(serverPackageCommand(pkg, "ws'\u0024(test)")).toContain("'\\''");
 });
});

it("runs the shell command with all six arguments, and refuses a bad digest before sudo", () => {
 const dir = mkdtempSync(join(tmpdir(), "server-package-"));
 try {
  const fixture = "#!/bin/sh\necho fixture\n";
  writeFileSync(join(dir, "installer"), fixture);
  writeFileSync(join(dir, "curl"), "#!/bin/sh\ncp \"$FIXTURE\" install.sh\n", {mode:0o755});
  writeFileSync(join(dir, "sudo"), "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$CAPTURE\"\n", {mode:0o755});
  const configured = {...pkg, installer_sha256:createHash("sha256").update(fixture).digest("hex")};
  const workspace = "ws'$(echo unwanted)";
  const env = {...process.env, PATH:dir+":"+process.env.PATH, FIXTURE:join(dir,"installer"), CAPTURE:join(dir,"args")};
  const success = spawnSync("bash", ["-c",serverPackageCommand(configured,workspace)!],{env});
  expect(success.status).toBe(0);
  expect(readFileSync(join(dir,"args"),"utf8").trim().split("\n")).toEqual([
    "bash","install.sh","--package",pkg.package_url,"--sha256",pkg.package_sha256,
    "--server-url",pkg.server_url,"--app-url",pkg.app_url,"--gateway-url",pkg.gateway_url,
    "--workspace",workspace,
  ]);
  unlinkSync(join(dir,"args"));
  const failure = spawnSync("bash", ["-c",serverPackageCommand({...configured,installer_sha256:"0".repeat(64)},workspace)!],{env});
  expect(failure.status).not.toBe(0);
  expect(existsSync(join(dir,"args"))).toBe(false);
 } finally { rmSync(dir,{recursive:true,force:true}); }
});
