// @vitest-environment jsdom
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";
import TaskPanelDetails from "./TaskPanelDetails";
import type { Todo } from "../../lib/todos";

vi.mock("../../features/todos/todo-actions", () => ({ useTodoCompletion: () => vi.fn() }));
vi.mock("../../lib/api", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../lib/api")>()),
  credentialOwner: () => "owner",
  subscribeCredentialOwner: () => () => undefined,
}));
vi.mock("../../lib/manager-choice", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../lib/manager-choice")>()),
  defaultManager: () => "manager",
}));
vi.mock("../../lib/router", () => ({ href: () => "/todos/demo" }));
vi.mock("./Tasks", () => ({ useTaskLookup: () => () => undefined }));
vi.mock("./ReviewChecklist", () => ({
  ReviewChecklist: ({ itemPass }: { itemPass?: boolean }) => <section data-testid="criteria" data-item-pass={itemPass ? "true" : "false"} />,
}));
vi.mock("./TaskBrief", () => ({ TaskBriefPanel: () => null }));
vi.mock("./TaskWaitInfo", () => ({ TaskWaitInfo: () => null }));
vi.mock("../TodoStageBar", () => ({ prLink: () => undefined }));
vi.mock("../../features/external-sources/ExternalSourcesEntry", () => ({ ExternalSourcesEntry: ({ children }: { children: React.ReactNode }) => <>{children}</> }));
vi.mock("../../ui/TaskRepositoryBindingsEditor", () => ({ TodoRepositoryBindings: () => null }));

const todo: Todo = { id: "demo", title: "Report", created_at: "", updated_at: "" };

describe("task details criterion actions", () => {
  it("enables revision-bound Pass on each full-detail row", () => {
    const html = renderToStaticMarkup(<TaskPanelDetails todo={todo} />);
    expect(html).toContain('data-testid="criteria"');
    expect(html).toContain('data-item-pass="true"');
  });
});
