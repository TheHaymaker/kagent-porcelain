import "@testing-library/jest-dom/vitest";

// React Flow (the crew's control flow, P5.11) measures its viewport and
// nodes; jsdom has no layout, so it gets an observer that never fires.
globalThis.ResizeObserver ??= class {
  observe() {}
  unobserve() {}
  disconnect() {}
} as unknown as typeof ResizeObserver;

// React Flow measures an edge's label to draw its background; jsdom's SVG
// has no getBBox. The workflow canvas (P6.3) draws labelled edges in tests.
const svg = globalThis.SVGElement?.prototype as (SVGElement & { getBBox?: () => { x: number; y: number; width: number; height: number } }) | undefined;
if (svg && !svg.getBBox) svg.getBBox = () => ({ x: 0, y: 0, width: 0, height: 0 });
