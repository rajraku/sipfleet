import { describe, expect, it } from "vitest";
import { since } from "./format";

describe("since", () => {
  it("counts minutes and seconds", () => {
    const now = Date.parse("2026-12-14T10:00:00Z");
    expect(since("2026-12-14T09:58:55Z", now)).toBe("1:05");
    expect(since("2026-12-14T09:59:51Z", now)).toBe("0:09");
    expect(since("0001-01-01T00:00:00Z", now)).toBe("");
    expect(since(undefined, now)).toBe("");
  });
});
