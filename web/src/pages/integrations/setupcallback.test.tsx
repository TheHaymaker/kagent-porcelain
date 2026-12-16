import { afterEach, describe, expect, it } from "vitest";
import { render, screen } from "@testing-library/react";
import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { MemoryRouter, Route, Routes } from "react-router";
import { setApiTransport } from "@/api/transport";
import { IntegrationService, IntegrationSetupSchema, IntegrationSetupStatus, IntegrationSetupWayIn } from "@/gen/workbench/v1/integrations_pb";
import { useServices } from "@/test/render";
import { IntegrationSetupCallbackPage } from "./IntegrationSetupCallbackPage";

afterEach(() => setApiTransport(undefined));

function at(path: string) {
  return render(
    <MemoryRouter initialEntries={[path]}>
      <Routes>
        <Route path="/integrations/setup/gitlab/callback" element={<IntegrationSetupCallbackPage />} />
      </Routes>
    </MemoryRouter>,
  );
}

describe("the GitLab sign-in callback", () => {
  it("hands GitLab's state and code to Workbench once and shows the run", async () => {
    const sent: string[] = [];
    useServices((r) =>
      r.service(IntegrationService, {
        completeIntegrationSetup(req) {
          sent.push(`${req.state}|${req.code}|${req.error}`);
          return {};
        },
        getIntegrationSetup(req) {
          return {
            setup: create(IntegrationSetupSchema, {
              id: req.id,
              target: "platform/api",
              wayIn: IntegrationSetupWayIn.CONNECT,
              status: IntegrationSetupStatus.FINISHED,
              integrationId: "int_1",
            }),
          };
        },
      }),
    );
    at("/integrations/setup/gitlab/callback?state=set_1.abc&code=c-1");
    expect(await screen.findByRole("link", { name: "Open the integration" })).toHaveAttribute("href", "/integrations/int_1");
    expect(sent).toEqual(["set_1.abc|c-1|"]);
    expect(window.location.search).toBe("");
  });

  it("says what went wrong", async () => {
    useServices((r) =>
      r.service(IntegrationService, {
        completeIntegrationSetup() {
          throw new ConnectError("this sign-in has run out or was already used", Code.InvalidArgument);
        },
        getIntegrationSetup() {
          return { setup: create(IntegrationSetupSchema, { id: "set_2", target: "platform/api" }) };
        },
      }),
    );
    at("/integrations/setup/gitlab/callback?state=set_2.abc&code=c-1");
    expect(await screen.findByRole("alert")).toHaveTextContent(/run out or was already used/);
  });

  it("explains a visit with no sign-in", async () => {
    at("/integrations/setup/gitlab/callback");
    expect(await screen.findByRole("alert")).toHaveTextContent(/Start the setup from its card/);
  });
});
