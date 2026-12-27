import assert from "node:assert/strict";
import { test } from "node:test";
import { Linter } from "eslint";
import reactConfig from "./react.js";

const linter = new Linter();

// Through the shared React config, so an unwired rule fails here too.
function flagged(code) {
  const messages = linter.verify(code, reactConfig, "fixture.tsx");
  const fatal = messages.find((m) => m.fatal);
  if (fatal) throw new Error(`fixture failed to parse: ${fatal.message}`);
  return messages.some((m) => m.ruleId === "multica-tailwind/container-query-variant");
}

const FLAGGED = [
  ["className", '<div className="max-@2xl:hidden" />;'],
  ["stacked variant", '<div className="flex lg:max-@md:flex-col" />;'],
  ["cn() argument", 'cn("flex", narrow && "max-@sm:hidden");'],
  ["template literal", "const c = `p-2 max-@2xl:${x}`;"],
];

const ALLOWED = [
  ["correct order", '<div className="@max-2xl:hidden @2xl:flex" />;'],
  ["viewport max variant", '<div className="max-md:hidden" />;'],
  ["look-alike word", 'const s = "climax-@home";'],
];

for (const [name, code] of FLAGGED) {
  test(`flags a reversed variant in a ${name}`, () => assert.equal(flagged(code), true));
}

for (const [name, code] of ALLOWED) {
  test(`allows ${name}`, () => assert.equal(flagged(code), false));
}
