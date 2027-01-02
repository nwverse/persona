// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import type { Session } from "../../lib/types";
import { QueuePanel } from "../shell/chat/QueuePanel";
import { RefusalUpdatesPausedLine } from "./RefusalUpdatesPausedLine";

const apiMock = vi.fn();
const toastMock = vi.fn();

vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  api: (...args: unknown[]) => apiMock(...args),
  enc: encodeURIComponent,
}));

vi.mock("../../ui/atoms", async (orig) => {
  const actual = await orig<typeof import("../../ui/atoms")>();
  return {
    ...actual,
    toast: (...args: unknown[]) => toastMock(...args),
  };
});

const baseSession = (overrides: Partial<Session> = {}): Session => ({
  machine_id: "server",
  session_id: "conv_refused",
  title: "Refused Chat",
  cwd: "/repo",
  assistant: true,
  state: "idle",
  status: "done",
  updated_at: "2026-06-01T12:00:00Z",
  updates_paused: true,
  updates_paused_count: 4,
  ...overrides,
});

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
});

afterEach(() => {
  apiMock.mockReset();
  toastMock.mockReset();
  document.body.innerHTML = "";
});

const confirmButton = () => document.body.querySelector<HTMLButtonElement>('[data-testid="confirm-resume-updates"]');
const cancelButton = () => document.body.querySelector<HTMLButtonElement>('[data-testid="cancel-resume-updates"]');
const confirmBody = () => document.body.querySelector<HTMLElement>('[data-testid="resume-updates-confirm-body"]');

describe("RefusalUpdatesPausedLine", () => {
  it("renders nothing when updates are not paused or for non-assistant sessions", () => {
    const host = document.createElement("div");
    document.body.appendChild(host);
    const root = createRoot(host);
    act(() => root.render(<RefusalUpdatesPausedLine session={baseSession({ updates_paused: false })} />));
    expect(host.innerHTML).toBe("");
    act(() => root.render(<RefusalUpdatesPausedLine session={baseSession({ assistant: false })} />));
    expect(host.innerHTML).toBe("");
    act(() => root.unmount());
  });

  it("explains the model-call grant before resuming, makes no request when reviewing or cancelling, and posts once confirmed (#52050)", async () => {
    apiMock.mockResolvedValueOnce({ queued_count: 4 });
    const host = document.createElement("div");
    document.body.appendChild(host);
    const root = createRoot(host);
    act(() => root.render(<RefusalUpdatesPausedLine session={baseSession({ updates_paused_count: 4 })} />));

    const line = host.querySelector('[data-testid="refusal-updates-paused"]');
    expect(line).not.toBeNull();
    expect(line?.getAttribute("role")).toBe("status");
    expect(line?.textContent).toContain(t("chat-refusal.updates_paused"));
    expect(host.querySelector('[data-testid="refusal-waiting-count"]')?.textContent).toContain(
      t("chat-refusal.updates_waiting", { count: 4 }),
    );
    const actions = host.querySelector('[data-testid="refusal-updates-actions"]');
    expect(actions).not.toBeNull();

    const btn = host.querySelector<HTMLButtonElement>('[data-testid="resume-updates"]');
    expect(btn).not.toBeNull();
    expect(btn?.textContent).toContain(t("chat-refusal.resume_updates"));

    // Reviewing the explanation makes no delivery request.
    act(() => btn!.click());
    expect(apiMock).not.toHaveBeenCalled();
    expect(confirmBody()?.textContent).toContain(t("chat-refusal.resume_updates_confirm_body"));
    expect(confirmButton()).not.toBeNull();
    expect(cancelButton()).not.toBeNull();

    // Cancelling makes no delivery request and closes the confirmation.
    act(() => cancelButton()!.click());
    expect(apiMock).not.toHaveBeenCalled();
    expect(document.body.querySelector('[role="dialog"]')).toBeNull();

    // Opening again and confirming submits once.
    act(() => btn!.click());
    await act(async () => {
      confirmButton()!.click();
    });
    expect(apiMock).toHaveBeenCalledTimes(1);
    expect(apiMock).toHaveBeenCalledWith(
      "/assistant/conversations/conv_refused/relays/deliver",
      { method: "POST" },
    );
    expect(toastMock).toHaveBeenCalledWith(t("chat-refusal.updates_resumed"), "ok");
    act(() => root.unmount());
  });

  it("shows paused status without count when zero updates are waiting and still requires confirmation", () => {
    const host = document.createElement("div");
    document.body.appendChild(host);
    const root = createRoot(host);
    act(() => root.render(<RefusalUpdatesPausedLine session={baseSession({ updates_paused_count: 0 })} />));

    const line = host.querySelector('[data-testid="refusal-updates-paused"]');
    expect(line?.textContent).toContain(t("chat-refusal.updates_paused"));
    expect(host.querySelector('[data-testid="refusal-waiting-count"]')).toBeNull();

    act(() => host.querySelector<HTMLButtonElement>('[data-testid="resume-updates"]')!.click());
    expect(apiMock).not.toHaveBeenCalled();
    expect(confirmBody()?.textContent).toContain(t("chat-refusal.resume_updates_confirm_body"));
    act(() => cancelButton()!.click());
    expect(apiMock).not.toHaveBeenCalled();
    act(() => root.unmount());
  });

  it("guards against synchronous double-clicks on confirm while a resume request is in flight (#52050)", async () => {
    let resolveResume!: (v: unknown) => void;
    apiMock.mockImplementationOnce(() => new Promise((resolve) => { resolveResume = resolve; }));
    const host = document.createElement("div");
    document.body.appendChild(host);
    const root = createRoot(host);
    act(() => root.render(<RefusalUpdatesPausedLine session={baseSession()} />));

    act(() => host.querySelector<HTMLButtonElement>('[data-testid="resume-updates"]')!.click());
    const confirm = confirmButton()!;
    act(() => {
      confirm.click();
      confirm.click();
    });
    expect(apiMock).toHaveBeenCalledTimes(1);
    expect(confirmButton()?.disabled).toBe(true);
    expect(confirmButton()?.getAttribute("aria-busy")).toBe("true");
    expect(cancelButton()?.disabled).toBe(true);

    await act(async () => resolveResume({ queued_count: 1 }));
    expect(toastMock).toHaveBeenCalledWith(t("chat-refusal.updates_resumed"), "ok");
    act(() => root.unmount());
  });

  it("prevents double submission across QueuePanel and RefusalUpdatesPausedLine for the same conversation (#52050)", async () => {
    let resolveResume!: (v: unknown) => void;
    let resolveDeliver!: (v: unknown) => void;
    apiMock
      .mockImplementationOnce(() => new Promise((resolve) => { resolveResume = resolve; }))
      .mockImplementationOnce(() => new Promise((resolve) => { resolveDeliver = resolve; }));
    const host = document.createElement("div");
    document.body.appendChild(host);
    const root = createRoot(host);
    const quietSession = baseSession({
      session_id: "conv_shared",
      queued: ["来自「日报」（不唤醒）：备忘"],
      queued_relayed: 1,
    });
    const renderBoth = (s: Session) => act(() => root.render(
      <>
        <QueuePanel session={s} draftKey="shared-flight" canEdit offline={false} persona="Nova" />
        <RefusalUpdatesPausedLine session={s} canEdit offline={false} />
      </>,
    ));

    // 1. Paused: QueuePanel has no Deliver now; start Resume updates from RefusalUpdatesPausedLine.
    renderBoth(quietSession);
    expect(host.querySelector("[data-queue-deliver-now]")).toBeNull();
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="resume-updates"]')!.click());
    act(() => confirmButton()!.click());
    expect(apiMock).toHaveBeenCalledTimes(1);

    // If updates_paused flips false while Resume is still in flight, QueuePanel's Deliver now stays blocked.
    renderBoth({ ...quietSession, updates_paused: false });
    const deliverBtn = host.querySelector<HTMLButtonElement>("[data-queue-deliver-now]")!;
    expect(deliverBtn).not.toBeNull();
    expect(deliverBtn.disabled).toBe(true);
    expect(deliverBtn.getAttribute("aria-busy")).toBe("true");
    act(() => deliverBtn.click());
    expect(apiMock).toHaveBeenCalledTimes(1);

    await act(async () => resolveResume({ queued_count: 1 }));
    expect(deliverBtn.disabled).toBe(false);

    // 2. Reverse direction: QueuePanel starts Deliver now, then updates_paused flips true mid-flight.
    act(() => deliverBtn.click());
    expect(apiMock).toHaveBeenCalledTimes(2);
    renderBoth({ ...quietSession, updates_paused: true });
    const resumeBtn = host.querySelector<HTMLButtonElement>('[data-testid="resume-updates"]')!;
    expect(resumeBtn.disabled).toBe(true);
    expect(resumeBtn.getAttribute("aria-busy")).toBe("true");
    act(() => resumeBtn.click());
    expect(confirmButton()).toBeNull();
    expect(apiMock).toHaveBeenCalledTimes(2);

    await act(async () => resolveDeliver({ queued_count: 1 }));
    act(() => root.unmount());
  });

  it("leaves no delivery action active across either surface under account restriction (#52050)", () => {
    const host = document.createElement("div");
    document.body.appendChild(host);
    const root = createRoot(host);
    const restricted = baseSession({
      turn_error_code: "account_restricted",
      turn_error: 'API Error: 503 {"error":{"code":"account_disabled"}}',
      queued: ["来自「日报」（不唤醒）：备忘"],
      queued_relayed: 1,
    });
    act(() => root.render(
      <>
        <QueuePanel session={restricted} draftKey="restricted" canEdit offline={false} persona="Nova" />
        <RefusalUpdatesPausedLine session={restricted} canEdit offline={false} />
      </>,
    ));

    expect(host.querySelector('[data-testid="refusal-updates-paused"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="resume-updates"]')).toBeNull();
    expect(host.querySelector("[data-queue-deliver-now]")).toBeNull();
    expect(host.querySelector("[data-queue-relayed-summary]")).not.toBeNull();
    act(() => root.unmount());
  });

  it("shows an error toast when resuming fails and disables the button when offline", async () => {
    apiMock.mockRejectedValueOnce(new Error("boom"));
    const host = document.createElement("div");
    document.body.appendChild(host);
    const root = createRoot(host);
    act(() => root.render(<RefusalUpdatesPausedLine session={baseSession()} />));

    const btn = host.querySelector<HTMLButtonElement>('[data-testid="resume-updates"]')!;
    act(() => btn.click());
    await act(async () => {
      confirmButton()!.click();
    });
    expect(toastMock).toHaveBeenCalledWith(t("chat-refusal.updates_resume_failed"), "error");

    act(() => root.render(<RefusalUpdatesPausedLine session={baseSession()} offline />));
    expect(host.querySelector<HTMLButtonElement>('[data-testid="resume-updates"]')?.disabled).toBe(true);
    act(() => root.unmount());
  });

  it("clears an open confirmation when going offline or losing eligibility so it does not reopen on reconnect (#52050)", () => {
    const host = document.createElement("div");
    document.body.appendChild(host);
    const root = createRoot(host);
    const open = () => act(() => host.querySelector<HTMLButtonElement>('[data-testid="resume-updates"]')!.click());

    // 1. Offline transition clears confirmOpen; reconnecting does not pop it back up.
    act(() => root.render(<RefusalUpdatesPausedLine session={baseSession()} offline={false} />));
    open();
    expect(confirmButton()).not.toBeNull();
    act(() => root.render(<RefusalUpdatesPausedLine session={baseSession()} offline />));
    expect(confirmButton()).toBeNull();
    act(() => root.render(<RefusalUpdatesPausedLine session={baseSession()} offline={false} />));
    expect(confirmButton()).toBeNull();

    // 2. Losing eligibility (accountRestricted) clears confirmOpen; recovering does not pop it back up.
    open();
    expect(confirmButton()).not.toBeNull();
    act(() => root.render(<RefusalUpdatesPausedLine session={baseSession()} accountRestricted />));
    expect(confirmButton()).toBeNull();
    act(() => root.render(<RefusalUpdatesPausedLine session={baseSession()} accountRestricted={false} />));
    expect(confirmButton()).toBeNull();
    expect(apiMock).not.toHaveBeenCalled();
    act(() => root.unmount());
  });

  it("tells an answer that comes late only in the conversation it belongs to", async () => {
    const answers: { resolve: (v: unknown) => void; reject: (e: Error) => void }[] = [];
    apiMock.mockImplementation(() => new Promise((resolve, reject) => answers.push({ resolve, reject })));
    const host = document.createElement("div");
    document.body.appendChild(host);
    const root = createRoot(host);
    const button = () => host.querySelector<HTMLButtonElement>('[data-testid="resume-updates"]')!;
    act(() => root.render(<RefusalUpdatesPausedLine session={baseSession()} />));
    act(() => button().click());
    await act(async () => confirmButton()!.click());
    act(() => root.render(<RefusalUpdatesPausedLine session={baseSession({ session_id: "conv_other" })} />));
    act(() => button().click()); // the other conversation's button is not busy
    await act(async () => confirmButton()!.click());
    expect(apiMock).toHaveBeenLastCalledWith("/assistant/conversations/conv_other/relays/deliver", { method: "POST" });
    await act(async () => answers[0].reject(new Error("late")));
    expect(toastMock).not.toHaveBeenCalled();
    act(() => root.unmount());
    await act(async () => answers[1].resolve({ queued_count: 1 }));
    expect(toastMock).not.toHaveBeenCalled();
  });
});
