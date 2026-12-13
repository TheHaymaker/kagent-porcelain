import "@testing-library/jest-dom/vitest";

// React Flow (the crew's control flow, P5.11) measures its viewport and
// nodes; jsdom has no layout, so it gets an observer that never fires.
globalThis.ResizeObserver ??= class {
  observe() {}
  unobserve() {}
  disconnect() {}
} as unknown as typeof ResizeObserver;
