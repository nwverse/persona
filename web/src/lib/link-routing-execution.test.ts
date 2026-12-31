import { beforeEach, describe, expect, it } from "vitest";
import { closePanel, getPanel } from "./panel";
import { openLinkInAppBrowser } from "./link-routing-execution";

describe("openLinkInAppBrowser", () => {
  beforeEach(() => closePanel());

  it("keeps the target machine and source comment owner separate for cross-machine rules", () => {
    openLinkInAppBrowser({
      machineId: "target-mac",
      sourceMachineId: "source-mac",
      sourceSessionId: "source-session",
      url: "https://docs.example.com/guide",
      allowPrivateNetwork: true,
    });
    expect(getPanel()).toEqual({
      kind: "preview",
      mid: "target-mac",
      sid: "",
      cwd: "",
      url: "https://docs.example.com/guide",
      allowPrivateNetwork: true,
      sourceMid: "source-mac",
      sourceSid: "source-session",
    });
  });

  it("never pairs a source session id with the target machine when the source machine is unknown", () => {
    openLinkInAppBrowser({
      machineId: "target-mac",
      sourceSessionId: "source-session",
      url: "https://docs.example.com/guide",
    });
    expect(getPanel()).toEqual({
      kind: "preview",
      mid: "target-mac",
      sid: "",
      cwd: "",
      url: "https://docs.example.com/guide",
    });
  });
});
