import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { Code, ConnectError } from "@connectrpc/connect";
import type { ChatEvent, SendMessageInput } from "@/api/chat/types";
import { api } from "@/api/clients";
import type { QuestionState } from "@/conversation/state";
import { renderMockPage, useMockWorld } from "@/test/render";
import { ConversationPage } from "./ConversationPage";
import { QuestionCard } from "./QuestionCard";
import { agentLabel, replyAnnouncement } from "./Reply";

/** A reply the test feeds event by event, like the stream of a turn. */
class Reply {
  private queue: ChatEvent[] = [];
  private wake?: () => void;
  private ended = false;
  private error?: unknown;
  push(...events: ChatEvent[]) {
    this.queue.push(...events);
    this.wake?.();
  }
  end() {
    this.ended = true;
    this.wake?.();
  }
  fail(error: unknown) {
    this.error = error;
    this.wake?.();
  }
  async *events(signal?: AbortSignal): AsyncGenerator<ChatEvent> {
    for (;;) {
      if (this.queue.length) {
        yield this.queue.shift()!;
        continue;
      }
      if (this.error) throw this.error;
      if (this.ended) return;
      await new Promise<void>((resolve, reject) => {
        this.wake = resolve;
        signal?.addEventListener("abort", () => reject(new DOMException("aborted", "AbortError")), { once: true });
      });
    }
  }
}

const chat = vi.hoisted(() => ({
  replies: [] as Reply[],
  sent: [] as SendMessageInput[],
  cancelled: [] as string[],
}));

vi.mock("@/api/chat/a2aChatClient", async (original) => ({
  ...(await original<typeof import("@/api/chat/a2aChatClient")>()),
  chatClient: () => ({
    history: async () => ({ messages: [], turns: [] }),
    send: (input: SendMessageInput) => {
      chat.sent.push(input);
      return chat.replies[chat.sent.length - 1]!.events(input.signal);
    },
    follow: () => new Reply().events(),
    cancel: async (_conversation: unknown, taskId: string) => {
      chat.cancelled.push(taskId);
    },
  }),
}));

const working: ChatEvent = { type: "status", state: "working", taskId: "task-1" };
const partial: ChatEvent[] = [
  { type: "message", message: { id: "m-agent", role: "agent", parts: [{ kind: "text", text: "Thanks. Here is how" }], createdAt: "2026-12-14T10:00:00Z", taskId: "task-1" } },
  { type: "delta", messageId: "m-agent", text: " I would do it.", taskId: "task-1" },
];

beforeEach(() => {
  chat.replies = [new Reply(), new Reply()];
  chat.sent = [];
  chat.cancelled = [];
  window.matchMedia = ((query: string) => ({ matches: false, media: query, addEventListener() {}, removeEventListener() {} })) as unknown as typeof window.matchMedia;
});
afterEach(cleanup);

// Not a hook, whatever its name: it swaps the API for a fresh mock world.
const mockWorld = useMockWorld;

/** Opens a new conversation with the Concierge and sends one message. */
async function ask(text = "A Monday report of no-shows by office") {
  const world = mockWorld({ defaultAgent: "workbench/workbench-concierge" });
  const { session } = await api.sessions.createSession({ agent: { namespace: "workbench", name: "workbench-concierge" }, requestId: "r1" });
  // The mock world starts every conversation with its scripted builder.
  world.sessions.get(session!.id)!.agent!.ref!.name = "workbench-concierge";
  renderMockPage(<ConversationPage />, `/c/${session!.id}`, "/c/:sessionId");
  const box = await screen.findByRole("textbox", { name: "Message the Concierge" });
  await waitFor(() => expect(screen.queryByText("Opening conversation…")).toBeNull());
  fireEvent.change(box, { target: { value: text } });
  fireEvent.keyDown(box, { key: "Enter" });
  await waitFor(() => expect(chat.sent).toHaveLength(1));
  return chat.replies[0]!;
}

const announcement = () => screen.getByTestId("reply-announcement");

describe("a Concierge reply", () => {
  it("streams with a Stop button and is announced once, when it is done", async () => {
    const reply = await ask();
    await act(async () => reply.push(working, ...partial));

    expect(await screen.findByText("Concierge is planning")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Stop" })).toBeEnabled();
    expect(screen.getByText(/Thanks\. Here is how I would do it\./)).toBeInTheDocument();
    // The streamed text is not in a live region, so it is not read out token by token.
    expect(screen.getByText(/Thanks\. Here is how/).closest("[aria-live]")).toBeNull();
    expect(announcement()).toBeEmptyDOMElement();
    expect(screen.getByRole("button", { name: "Send" })).toBeDisabled();

    await act(async () => {
      reply.push({ type: "delta", messageId: "m-agent", text: " Done.", taskId: "task-1" }, { type: "status", state: "completed", taskId: "task-1" });
      reply.end();
    });
    await waitFor(() => expect(announcement()).toHaveTextContent("Concierge has replied."));
    expect(announcement()).toHaveAttribute("aria-live", "polite");
    expect(screen.queryByRole("button", { name: "Stop" })).toBeNull();
    expect(screen.queryByText("Concierge is planning")).toBeNull();
  });

  it("stops when Stop is pressed, and says so once", async () => {
    const reply = await ask();
    await act(async () => reply.push(working, ...partial));
    fireEvent.click(await screen.findByRole("button", { name: "Stop" }));

    await waitFor(() => expect(chat.cancelled).toEqual(["task-1"]));
    await waitFor(() => expect(announcement()).toHaveTextContent("Stopped. Concierge did not finish replying."));
    expect(screen.queryByRole("button", { name: "Stop" })).toBeNull();
    // What had arrived stays, and the person can write again.
    expect(screen.getByText(/Thanks\. Here is how I would do it\./)).toBeInTheDocument();
    expect(screen.queryByRole("alert")).toBeNull();
    // And it says so on the page, with the request offered again.
    expect(await screen.findByText("You stopped Concierge")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    await waitFor(() => expect(chat.sent).toHaveLength(2));
    expect(chat.sent[1]!.text).toBe("A Monday report of no-shows by office");
  });

  it("says so when the turn was stopped somewhere else", async () => {
    const reply = await ask();
    await act(async () => {
      reply.push(working, ...partial, { type: "status", state: "canceled", taskId: "task-1" });
      reply.end();
    });
    expect(await screen.findByText("Concierge was stopped before it finished")).toBeInTheDocument();
    expect(screen.getByText(/Everything up to here is kept/)).toBeInTheDocument();
    expect(announcement()).toHaveTextContent("Stopped. Concierge did not finish replying.");
    expect(screen.getByRole("button", { name: "Try again" })).toBeInTheDocument();
  });

  it("redoes the step that failed when Try again is pressed on the composer's error", async () => {
    const reply = await ask();
    const list = vi.spyOn(api.approvals, "listSessionApprovals");
    list.mockRejectedValueOnce(new ConnectError("HTTP 503", Code.Unavailable));
    // A pause makes the page look for approvals, and that look fails.
    await act(async () => reply.push(working, { type: "status", state: "input_required", taskId: "task-1" }));
    const banner = await screen.findByText("We couldn't reach Workbench. Check your connection and try again.");
    const calls = list.mock.calls.length;
    fireEvent.click(within(banner.closest(".banner")!).getByRole("button", { name: "Try again" }));
    await waitFor(() => expect(list.mock.calls.length).toBeGreaterThan(calls));
    await waitFor(() => expect(screen.queryByText("We couldn't reach Workbench. Check your connection and try again.")).toBeNull());
    list.mockRestore();
  });

  it("says it couldn't reach the model, keeps the message, and tries again", async () => {
    const reply = await ask("A Monday report of no-shows by office");
    await act(async () => reply.fail(new ConnectError("upstream model unavailable", Code.Unavailable)));

    const alert = await screen.findByRole("alert");
    expect(within(alert).getByText("I couldn't reach the planning model just now")).toBeInTheDocument();
    expect(within(alert).getByText(/This is on our side, not something you did\. Nothing was started\./)).toBeInTheDocument();
    expect(within(alert).getByText("Your message is saved")).toBeInTheDocument();
    expect(announcement()).toHaveTextContent("Concierge couldn't reply. Your message is saved; you can try again.");
    expect(screen.getAllByText("A Monday report of no-shows by office")).toHaveLength(1);

    fireEvent.click(within(alert).getByRole("button", { name: "Try again" }));
    await waitFor(() => expect(chat.sent).toHaveLength(2));
    expect(chat.sent[1]!.text).toBe("A Monday report of no-shows by office");
    // The message is sent again, not written a second time.
    expect(screen.getAllByText("A Monday report of no-shows by office")).toHaveLength(1);
    expect(screen.queryByRole("alert")).toBeNull();
    expect(await screen.findByText("Concierge is planning")).toBeInTheDocument();
  });

  it("shows the same card when the turn itself fails", async () => {
    const reply = await ask();
    await act(async () => {
      reply.push(working, { type: "status", state: "failed", taskId: "task-1" });
      reply.end();
    });
    expect(await screen.findByRole("alert")).toHaveTextContent("I couldn't reach the planning model just now");
    expect(screen.getByRole("button", { name: "Try again" })).toBeInTheDocument();
  });
});

describe("reply wording", () => {
  it("names the agent the conversation is with", () => {
    expect(agentLabel("workbench/workbench-concierge")).toMatchObject({ name: "Concierge", initial: "C", concierge: true });
    expect(agentLabel("workbench/workbench-builder")).toMatchObject({ name: "Builder", concierge: false });
  });

  it("announces how the reply ended", () => {
    expect(replyAnnouncement("Concierge", "question")).toBe("Concierge has a question for you.");
    expect(replyAnnouncement("Concierge", "approval")).toBe("Concierge is waiting for an approval.");
  });
});

describe("a question's choices", () => {
  const question = (questions: QuestionState["request"]["questions"], answers?: string[][]): QuestionState => ({
    request: { kind: "ask_user", requestId: "q1", taskId: "task-1", askedBy: "Concierge", questions } as QuestionState["request"],
    answers,
  });

  it("are buttons: one question with one answer is sent by pressing a choice", () => {
    const onAnswer = vi.fn();
    render(
      <QuestionCard
        question={question([{ question: "Should the connector only read appointments, or also book them?", choices: ["Only read", "Read and book"], multiple: false }])}
        disabled={false}
        onAnswer={onAnswer}
      />,
    );
    expect(screen.queryByRole("button", { name: "Send answer" })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Only read" }));
    expect(onAnswer).toHaveBeenCalledWith([["Only read"]]);
  });

  it("take a typed answer instead", () => {
    const onAnswer = vi.fn();
    render(<QuestionCard question={question([{ question: "Read or book?", choices: ["Only read", "Read and book"], multiple: false }])} disabled={false} onAnswer={onAnswer} />);
    fireEvent.change(screen.getByLabelText("Or type your own answer"), { target: { value: "Read, and cancel too" } });
    fireEvent.click(screen.getByRole("button", { name: "Send answer" }));
    expect(onAnswer).toHaveBeenCalledWith([["Read, and cancel too"]]);
  });

  it("are picked and sent together when there are several questions or answers", () => {
    const onAnswer = vi.fn();
    render(
      <QuestionCard
        question={question([
          { question: "Who uses it?", choices: ["My team", "Everyone"], multiple: false },
          { question: "Which offices?", choices: ["Northgate", "Riverside", "Elm Park"], multiple: true },
        ])}
        disabled={false}
        onAnswer={onAnswer}
      />,
    );
    const send = screen.getByRole("button", { name: "Send answer" });
    expect(send).toBeDisabled();
    fireEvent.click(screen.getByRole("button", { name: "My team" }));
    fireEvent.click(screen.getByRole("button", { name: "Northgate" }));
    fireEvent.click(screen.getByRole("button", { name: "Elm Park" }));
    expect(onAnswer).not.toHaveBeenCalled();
    expect(screen.getByRole("button", { name: "My team" })).toHaveAttribute("aria-pressed", "true");
    fireEvent.click(send);
    expect(onAnswer).toHaveBeenCalledWith([["My team"], ["Northgate", "Elm Park"]]);
  });

  it("show the answer given once answered", () => {
    render(<QuestionCard question={question([{ question: "Read or book?", choices: ["Only read", "Read and book"], multiple: false }], [["Only read"]])} disabled={false} onAnswer={() => {}} />);
    expect(screen.getByText("Only read")).toBeInTheDocument();
    expect(screen.queryByRole("button")).toBeNull();
  });
});
