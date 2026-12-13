/** The crew secrets screen and its form (P4.4). */
import { afterEach, describe, expect, it } from "vitest";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { Code, ConnectError, createRouterTransport } from "@connectrpc/connect";
import { setApiTransport } from "@/api/transport";
import { CrewService } from "@/gen/workbench/v1/crews_pb";
import { CrewSecretService } from "@/gen/workbench/v1/secrets_pb";
import { renderMockPage, useMockWorld } from "@/test/render";
import { CrewSecretsPage } from "./CrewSecretsPage";

// Made up for the test; long enough to have a hint.
const VALUE = "wbtest-0123456789-abcdefghij-TAIL";
const PATTERN = "/crews/:crewId/secrets";

afterEach(() => setApiTransport(undefined));

function open(path = "/crews/crew_finance/secrets") {
  return renderMockPage(<CrewSecretsPage />, path, PATTERN);
}

async function store(user: ReturnType<typeof userEvent.setup>, name: string, value: string, purpose = "") {
  await user.click(await screen.findByRole("button", { name: "Add a secret" }));
  const dialog = await screen.findByRole("dialog", { name: "Add a secret" });
  await user.type(within(dialog).getByLabelText("Name"), name);
  if (purpose) await user.type(within(dialog).getByLabelText(/What it's for/), purpose);
  await user.type(within(dialog).getByLabelText("Secret"), value);
  await user.click(within(dialog).getByRole("button", { name: "Store secret" }));
}

describe("crew secrets", () => {
  it("starts empty and says where a secret's name comes from", async () => {
    useMockWorld();
    open();
    expect(await screen.findByText("No secrets yet")).toBeInTheDocument();
    expect(screen.getByText(/Never paste a password or key into a chat/)).toBeInTheDocument();
  });

  it("stores a secret through a password field and never shows it again", async () => {
    useMockWorld();
    const user = userEvent.setup();
    open();
    await user.click(await screen.findByRole("button", { name: "Add a secret" }));
    const dialog = await screen.findByRole("dialog", { name: "Add a secret" });
    const field = within(dialog).getByLabelText("Secret");
    expect(field).toHaveAttribute("type", "password");
    expect(field).toHaveAttribute("autocomplete", "new-password");
    const save = within(dialog).getByRole("button", { name: "Store secret" });
    expect(save).toBeDisabled();
    await user.type(within(dialog).getByLabelText("Name"), "crm-lookup-upstream");
    await user.type(within(dialog).getByLabelText(/What it's for/), "Read-only key for the CRM");
    await user.type(field, VALUE);
    await user.click(save);

    const row = (await screen.findByRole("rowheader", { name: "crm-lookup-upstream" })).closest("tr")!;
    expect(within(row).getByText("Read-only key for the CRM")).toBeInTheDocument();
    expect(within(row).getByText("Hidden, ends in TAIL")).toBeInTheDocument();
    expect(await screen.findByText(/Workbench won't show it again/)).toBeInTheDocument();
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Add a secret" })).toBeNull());
    // Nothing on the page holds the value: no text, and no field left filled.
    expect(document.body.textContent).not.toContain(VALUE);
    expect([...document.querySelectorAll("input")].some((i) => i.value.includes("wbtest"))).toBe(false);
  });

  it("refuses a name that could not be a secret's name before anything is sent", async () => {
    useMockWorld();
    const user = userEvent.setup();
    open();
    await user.click(await screen.findByRole("button", { name: "Add a secret" }));
    const dialog = await screen.findByRole("dialog", { name: "Add a secret" });
    await user.type(within(dialog).getByLabelText("Name"), "has_underscore");
    await user.type(within(dialog).getByLabelText("Secret"), VALUE);
    expect(within(dialog).getByLabelText("Name")).toHaveAttribute("aria-invalid", "true");
    expect(within(dialog).getByRole("button", { name: "Store secret" })).toBeDisabled();
  });

  it("replaces a value without showing the old one, and forgets after a confirm", async () => {
    useMockWorld();
    const user = userEvent.setup();
    open();
    await store(user, "crm", VALUE);
    await user.click(await screen.findByRole("button", { name: "Replace crm" }));
    const dialog = await screen.findByRole("dialog", { name: "Replace crm" });
    expect(within(dialog).getByLabelText("Name")).toBeDisabled();
    expect(within(dialog).getByLabelText("Secret")).toHaveValue("");
    await user.type(within(dialog).getByLabelText("Secret"), "rotated-made-up-value-9876");
    await user.click(within(dialog).getByRole("button", { name: "Replace secret" }));
    expect(await screen.findByText("Hidden, ends in 9876")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Forget crm" }));
    const confirm = await screen.findByRole("dialog", { name: "Forget crm?" });
    expect(within(confirm).getByText(/stops working/)).toBeInTheDocument();
    await user.click(within(confirm).getByRole("button", { name: "Forget secret" }));
    expect(await screen.findByText("No secrets yet")).toBeInTheDocument();
  });

  it("opens the form with the name from a link, so an agent can send people here", async () => {
    useMockWorld();
    open("/crews/crew_finance/secrets?name=crm-lookup-upstream&for=CRM%20lookup");
    const dialog = await screen.findByRole("dialog", { name: "Add a secret" });
    expect(within(dialog).getByLabelText("Name")).toHaveValue("crm-lookup-upstream");
    expect(within(dialog).getByLabelText(/What it's for/)).toHaveValue("For CRM lookup");
    expect(within(dialog).getByLabelText("Secret")).toHaveValue("");

    // Storing closes the form for good; the reloaded list doesn't reopen it.
    const user = userEvent.setup();
    await user.type(within(dialog).getByLabelText("Secret"), VALUE);
    await user.click(within(dialog).getByRole("button", { name: "Store secret" }));
    expect(await screen.findByRole("rowheader", { name: "crm-lookup-upstream" })).toBeInTheDocument();
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    await new Promise((r) => setTimeout(r, 50));
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("never takes a value from a link", async () => {
    useMockWorld();
    open(`/crews/crew_finance/secrets?name=crm&value=${VALUE}&secret=${VALUE}`);
    const dialog = await screen.findByRole("dialog", { name: "Add a secret" });
    expect(within(dialog).getByLabelText("Secret")).toHaveValue("");
  });

  it("shows the error and keeps the form when the server refuses", async () => {
    useMockWorld();
    setApiTransport(
      createRouterTransport((router) => {
        router.service(CrewService, { getCrew: async () => ({ crew: { id: "c1", name: "Ops" } }) });
        router.service(CrewSecretService, {
          listCrewSecrets: async () => ({ secrets: [], callerMayAdd: true }),
          putCrewSecret: async () => {
            throw new ConnectError("the secret must be one line", Code.InvalidArgument);
          },
        });
      }),
    );
    const user = userEvent.setup();
    open("/crews/c1/secrets");
    await store(user, "crm", VALUE);
    const dialog = screen.getByRole("dialog", { name: "Add a secret" });
    expect(await within(dialog).findByRole("alert")).toHaveTextContent(/one line/);
  });

  it("offers no changes on someone else's secret, and no Add without a key", async () => {
    useMockWorld();
    setApiTransport(
      createRouterTransport((router) => {
        router.service(CrewService, { getCrew: async () => ({ crew: { id: "c1", name: "Ops" } }) });
        router.service(CrewSecretService, {
          listCrewSecrets: async () => ({
            secrets: [{ id: "s1", crewId: "c1", name: "crm", hint: "…", setBy: { id: "u-leo", displayName: "Leo Brandt" }, callerMayChange: false }],
            callerMayAdd: false,
          }),
        });
      }),
    );
    open("/crews/c1/secrets");
    expect(await screen.findByText(/Only Leo Brandt or a maintainer can change it/)).toBeInTheDocument();
    expect(screen.getByText("Hidden")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Add a secret" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Replace crm" })).toBeNull();
  });

  it("says so when the list can't load, with a way to try again", async () => {
    useMockWorld();
    setApiTransport(
      createRouterTransport((router) => {
        router.service(CrewService, { getCrew: async () => ({ crew: { id: "c1", name: "Ops" } }) });
        router.service(CrewSecretService, {
          listCrewSecrets: async () => {
            throw new ConnectError("database is down", Code.Unavailable);
          },
        });
      }),
    );
    open("/crews/c1/secrets");
    expect(await screen.findByText("Couldn't load this crew's secrets")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Try again" })).toBeInTheDocument();
  });
});
