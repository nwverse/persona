// The sidebar draws many of its parts from chunks of their own (#52516). A test that looks at the sidebar after a few
// turns of the event loop passes only when another file in its shard loaded them first (docs/lessons/testing.md,
// #52631), so it loads them before its first case:
//
//   beforeAll(loadSidebarParts, 60_000);
//
// Not here: what a case asks for itself, such as a row's menu (ConversationRowMenu) or its hover card.
import { preloadAgentsAdd } from "../views/agents/AgentsAddLazy";
import { preloadAssistantSwitcher } from "../views/AssistantSwitcherLazy";
import { preloadSidebarDirections } from "../views/SidebarDirectionsLazy";
import { preloadSidebarPageList } from "../views/SidebarPageListLazy";
import { preloadSidebarTree } from "../views/SidebarTreeLazy";

export const loadSidebarParts = () => Promise.all([
  preloadAgentsAdd(), preloadAssistantSwitcher(), preloadSidebarDirections(), preloadSidebarPageList(), preloadSidebarTree(),
  import("../lib/machine-diagnosis"), import("../lib/navigation-sync"), import("../lib/read-setting"), import("../ui/coding-agent-avatar-parts"),
  import("../views/agents/HerdrNotices"), import("../views/agents/HubNoticeBody"), import("../views/assistant/MochiFace"), import("../views/pending-work-source"),
  import("../views/SectionAdd"), import("../views/SidebarSpaces"), import("../views/UsageBars"),
]);
