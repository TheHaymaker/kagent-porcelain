import type { ReactElement } from "react";
import { render } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router";
import { createRouterTransport, type ConnectRouter } from "@connectrpc/connect";
import { setApiTransport } from "@/api/transport";
import { AuthProvider } from "@/auth/AuthContext";
import { normaliseConfig, setConfig, type WorkbenchConfig } from "@/config";
import { createMockTransport } from "@/mock/transport";
import { resetMockWorld, type World } from "@/mock/world";
import { ToastProvider } from "@/ui/Toast";
import { ConfirmProvider } from "@/ui/useConfirm";

export function renderWithRouter(ui: ReactElement) {
  return render(<MemoryRouter>{ui}</MemoryRouter>);
}

/** Serves the given service implementations in-process for one test. */
export function useServices(routes: (router: ConnectRouter) => void) {
  setApiTransport(createRouterTransport(routes));
}

/** A fresh mock world with no delays, served as the API, in mock mode. */
export function useMockWorld(cfg: Partial<WorkbenchConfig> = {}): World {
  setConfig(normaliseConfig({ mock: true, ...cfg }));
  const world = resetMockWorld(0);
  setApiTransport(createMockTransport(world));
  return world;
}

/**
 * Renders a page signed in as the mock person, at `path` matched by
 * `pattern`: the path the browser takes in mock mode.
 */
export function renderMockPage(ui: ReactElement, path: string, pattern = path) {
  return render(
    <AuthProvider>
      <ToastProvider>
        <ConfirmProvider>
          <MemoryRouter initialEntries={[path]}>
            <Routes>
              <Route path={pattern} element={ui} />
            </Routes>
          </MemoryRouter>
        </ConfirmProvider>
      </ToastProvider>
    </AuthProvider>,
  );
}
