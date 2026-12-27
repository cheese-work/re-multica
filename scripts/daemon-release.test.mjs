import { test } from "node:test";
import assert from "node:assert/strict";
import { generateKeyPairSync } from "node:crypto";
import { mkdtempSync, mkdirSync, writeFileSync, readFileSync, readdirSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { spawnSync } from "node:child_process";
import { publish, deploy } from "./daemon-release.mjs";

function fixture(t) {
  const dir = mkdtempSync(join(tmpdir(), "publisher-"));
  t.after(() => rmSync(dir, {recursive:true, force:true}));
  const key = join(dir,"key.pem"), binary = join(dir,"multica");
  writeFileSync(key, generateKeyPairSync("ed25519").privateKey.export({format:"pem",type:"pkcs8"}), {mode:0o600});
  writeFileSync(binary,"candidate");
  return {dir,root:join(dir,"public"),state:join(dir,"private"),key,binary,origin:"https://release.example.ts.net",channel:"stable",version:"1.3.0"};
}

test("bad inputs preserve policy; retries advance durable generation", t => {
  const o=fixture(t); publish(o);
  const old=readFileSync(join(o.root,"policy.json"));
  for(const bad of [{origin:"https://example.com"},{origin:o.origin+"/path"},{version:"bad"},{state:o.root},{key:join(o.root,"key")}]) {
    assert.throws(()=>publish({...o,...bad}));
    assert.deepEqual(readFileSync(join(o.root,"policy.json")),old);
  }
  writeFileSync(join(o.state,"generation"),"bad");
  assert.throws(()=>publish(o),/counter/);
  assert.deepEqual(readFileSync(join(o.root,"policy.json")),old);
  writeFileSync(join(o.state,"generation"),"8"); // interrupted publication after reservation
  assert.equal(publish(o).generation,9);
  assert.deepEqual(readdirSync(o.state),["generation"]);
  const before=readFileSync(join(o.root,"policy.json"));
  mkdirSync(join(o.root,"policy.json.tmp")); // policy write fails after the counter and archive sync
  assert.throws(()=>publish(o));
  assert.equal(readFileSync(join(o.state,"generation"),"utf8"),"10");
  assert.deepEqual(readFileSync(join(o.root,"policy.json")),before);
  rmSync(join(o.root,"policy.json.tmp"),{recursive:true});
  assert.equal(publish(o).generation,11);
});

test("CLI publishes only the served backend, including a rollback predecessor", t => {
  const o=fixture(t), sha="a".repeat(40), backend="example/backend@sha256:"+"b".repeat(64);
  const state=join(o.dir,"cd"); mkdirSync(state);
  writeFileSync(join(state,"marker.json"),JSON.stringify({sha,backend,state:"suspended",rolledBackFrom:"c".repeat(40)}));
  const podman=join(o.dir,"podman.mjs");
  writeFileSync(podman, `#!/usr/bin/env node
import fs from 'node:fs'; const a=process.argv.slice(2);
if(a[0]==='inspect') console.log(${JSON.stringify(backend+"|running")});
else if(a[0]==='cp') fs.copyFileSync(${JSON.stringify(o.binary)},a[2]);
else console.log(${JSON.stringify(JSON.stringify({"org.opencontainers.image.revision":sha,"org.opencontainers.image.version":o.version}))});
`, {mode:0o755});
  const config=join(o.dir,"host.env");
  writeFileSync(config,Object.entries({STATE_DIR:state,BACKEND_CONTAINER:"backend",PODMAN:podman,RELEASE_ROOT:o.root,RELEASE_STATE:o.state,RELEASE_KEY:o.key,RELEASE_ORIGIN:o.origin}).map(([k,v])=>k+"="+v).join("\n"));
  const run=()=>spawnSync(process.execPath,["scripts/daemon-release.mjs",config,sha],{encoding:"utf8"});
  const first=run(); assert.equal(first.status,0,first.stderr); assert.equal(JSON.parse(first.stdout).generation,1);
  assert.throws(()=>deploy(config,"d".repeat(40)),/served commit/);
  const next=run(); assert.equal(next.status,0,next.stderr); assert.equal(JSON.parse(next.stdout).generation,2);
  const policy=JSON.parse(Buffer.from(JSON.parse(readFileSync(join(o.root,"policy.json"))).payload,"base64"));
  assert.equal(policy.Version,o.version);
  assert.equal(policy.ServerMin,"1.3.0");
  assert.equal(readdirSync(o.root).filter(n=>n.endsWith(".tar.gz")).length,2);
});
