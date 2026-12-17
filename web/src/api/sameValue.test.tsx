import { render } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { JsonView } from "@/ui/JsonView";
import { sameValue, sortedKeys } from "./sameValue";

describe("sameValue", () => {
  it("ignores object key order, at any depth", () => {
    expect(sameValue({ a: 1, b: { c: [1, { d: "x", e: 2n }] } }, { b: { c: [1, { e: 2n, d: "x" }] }, a: 1 })).toBe(true);
  });
  it("sees real changes", () => {
    expect(sameValue({ a: 1 }, { a: 2 })).toBe(false);
    expect(sameValue({ a: 1 }, { a: 1, b: undefined })).toBe(false);
    expect(sameValue([1, 2], [2, 1])).toBe(false);
    expect(sameValue(new Uint8Array([1, 2]), new Uint8Array([1, 3]))).toBe(false);
    expect(sameValue(new Date(1), new Date(2))).toBe(false);
    expect(sameValue(null, {})).toBe(false);
  });
  it("compares bytes, dates and maps by content", () => {
    expect(sameValue(new Uint8Array([1, 2]), new Uint8Array([1, 2]))).toBe(true);
    expect(sameValue(new Date(5), new Date(5))).toBe(true);
    expect(sameValue(new Map([["a", { x: 1, y: 2 }]]), new Map([["a", { y: 2, x: 1 }]]))).toBe(true);
  });
});

describe("JsonView", () => {
  it("prints the same content the same way whatever its key order", () => {
    const one = render(<JsonView value={{ b: 1, a: { d: 2, c: 3 } }} />).container.textContent;
    const two = render(<JsonView value={{ a: { c: 3, d: 2 }, b: 1 }} />).container.textContent;
    expect(one).toBe(two);
    expect(sortedKeys({ b: 1, a: 2 })).toEqual({ a: 2, b: 1 });
    expect(Object.keys(sortedKeys({ b: 1, a: 2 }) as object)).toEqual(["a", "b"]);
  });
});
