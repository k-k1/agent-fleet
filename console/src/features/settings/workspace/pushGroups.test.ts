import { describe, expect, it } from "vitest";
import { BUNDLE_KIND, parseBundle } from "./settingsBundle.ts";

const file = (notifications: unknown) =>
  parseBundle(JSON.stringify({ kind: BUNDLE_KIND, version: 2, exportedAt: "", sections: { notifications } }));

describe("the group switches of a settings file", () => {
  it("keeps them, the followed-or-chosen marker included", () => {
    const got = file({ off: [], offOrigins: ["own"], offGroups: ["project", "project-set"], onOrigins: ["project-child-turns"] });
    expect("bundle" in got && got.bundle.sections.notifications).toEqual({ off: [], offOrigins: ["own"], offGroups: ["project", "project-set"], onOrigins: ["project-child-turns"] });
  });
  it("leaves them unnamed for a file from before them", () => {
    const got = file({ off: [], offOrigins: ["own"] });
    expect("bundle" in got && got.bundle.sections.notifications).toEqual({ off: [], offOrigins: ["own"] });
  });
});
