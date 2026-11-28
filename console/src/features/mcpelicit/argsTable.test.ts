import { describe, expect, it } from "vitest";
import { argTable } from "./argsTable.ts";

const params = [
  { name: "messageId", title: "Message", description: "Which message" },
  { name: "messageFormat", description: "How much" },
  { name: "n" },
  { name: "obj" },
  { name: "s" },
];
const table = (args: string, toolParams = params) => argTable({ arguments: args, toolParams });

describe("argTable", () => {
  it("shows one row per argument with the schema's words and the value as the JSON spelled it", () => {
    const rows = table(`{"messageId": "1a21", "messageFormat":"METADATA_ONLY", "n": 1.0, "obj": { "a" : [1, 2.50, "x y"] }}`)!;
    expect(rows.map((r) => [r.name, r.title, r.description, r.value, r.key])).toEqual([
      ["messageId", "Message", "Which message", `"1a21"`, `"messageId"`],
      ["messageFormat", undefined, "How much", `"METADATA_ONLY"`, `"messageFormat"`],
      ["n", undefined, undefined, "1.0", `"n"`],
      ["obj", undefined, undefined, `{"a":[1,2.50,"x y"]}`, `"obj"`],
    ]);
  });
  it("tells a string from a literal, and a control character from none", () => {
    const v = (args: string) => table(args)![0].value;
    expect(v(`{"s":"null"}`)).toBe(`"null"`);
    expect(v(`{"s":null}`)).toBe("null");
    expect(v(`{"s":"true"}`)).not.toBe(v(`{"s":true}`));
    expect(v(`{"s":"a\\nb"}`)).not.toBe(v(`{"s":"ab"}`));
    expect(v(`{"s":"a\\u202Eb"}`)).toBe(`"a\\u202Eb"`);
    expect(v(`{"s":"  "}`)).toBe(`"  "`);
    expect(v(`{"s":""}`)).toBe(`""`);
    expect(v(`{"s":{"k":"\\u202E"}}`)).toBe(`{"k":"\\u202E"}`);
  });
  it("keeps the exact key of a name with spaces, controls or hidden characters", () => {
    const rows = argTable({ arguments: `{"a b":1,"c\\u202Ed":2}`, toolParams: [{ name: "a b" }, { name: "c\u202Ed" }] })!;
    expect(rows.map((r) => r.key)).toEqual([`"a b"`, `"c\\u202Ed"`]);
  });
  it("gives no table, and does not throw, for a value nested deeper than the reader goes", () => {
    for (const depth of [100, 8000]) {
      const deep = "[".repeat(depth) + "]".repeat(depth);
      expect(() => table(`{"obj":${deep}}`)).not.toThrow();
      expect(table(`{"obj":${deep}}`)).toBeNull();
    }
    const ok = "[".repeat(50) + "]".repeat(50);
    expect(table(`{"obj":${ok}}`)).not.toBeNull();
  });
  it("gives no table when it could not stand for the call", () => {
    for (const bad of [
      `{"n":1,"n":2}`, // a member twice
      `{"n":1,"\\u006e":2}`, // twice, spelled differently
      `{"nope":1}`, // an argument the schema does not describe
      `{"n":1} x`, // not one object
      `[1]`,
      `{"n":NaN}`,
      `{"s":"\\ud800"}`, // a lone surrogate
      `{"n":`,
      `{"obj":{"a":1,"a":2}}`, // a member twice, deeper down
      `{"obj":[{"a":1,"\\u0061":2}]}`,
      `{"obj":{"a":1,}}`, // broken syntax inside a value
      `{"obj":[1,2}`,
      `{"obj":tru}`,
      `{}`, // nothing to tabulate
    ]) {
      expect(table(bad), bad).toBeNull();
    }
    expect(argTable({ arguments: `{"n":1}` })).toBeNull(); // no schema
    expect(argTable({ toolParams: params })).toBeNull(); // no arguments
  });
});
