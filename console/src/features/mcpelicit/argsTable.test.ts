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
  it("shows one row per argument with the schema's words and the value as sent", () => {
    const rows = table(`{"messageId": "1a21", "messageFormat":"METADATA_ONLY", "n": 1.0, "obj": { "a" : [1, 2.50, "x y"] }}`)!;
    expect(rows.map((r) => [r.name, r.title, r.description, r.value, r.text])).toEqual([
      ["messageId", "Message", "Which message", "1a21", true],
      ["messageFormat", undefined, "How much", "METADATA_ONLY", true],
      ["n", undefined, undefined, "1.0", false],
      ["obj", undefined, undefined, `{"a":[1,2.50,"x y"]}`, false],
    ]);
  });
  it("marks hidden characters in a string and escapes them in nested JSON", () => {
    const rows = table(`{"s":"a\\u202Eb","obj":{"k":"\\u202E"}}`)!;
    expect(rows[0].value).toBe("a⟨U+202E⟩b");
    expect(rows[1].value).toBe(`{"k":"\\u202E"}`);
  });
  it("shows a blank string as its literal", () => {
    expect(table(`{"s":"  "}`)![0]).toMatchObject({ value: `"  "`, text: false });
    expect(table(`{"s":""}`)![0]).toMatchObject({ value: `""`, text: false });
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
      `{}`, // nothing to tabulate
    ]) {
      expect(table(bad), bad).toBeNull();
    }
    expect(argTable({ arguments: `{"n":1}` })).toBeNull(); // no schema
    expect(argTable({ toolParams: params })).toBeNull(); // no arguments
  });
});
