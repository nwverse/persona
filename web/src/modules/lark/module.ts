// The Messages module descriptor: routes `/messages`, registers its sidebar entry right after Inbox,
// and keeps a shortcut row in Settings › Connectors › Lark pointing to the independent Settings › Messages page.
// Its sidebar visibility is controlled solely by the browser's Settings › Messages switch (`messages.home`),
// without requiring any specific connector extension to be installed or connected.
import { byLanguage, t, type CatalogModule } from "../../i18n";
import { moduleFeature } from "../../core/module-flags";
import type { ModuleDescriptor } from "../../core/module-host";
import { getMessagesHome, messagesHomeShown } from "../../lib/messages-home";

export const lark: ModuleDescriptor = {
  id: "lark",
  feature: moduleFeature("lark"),
  title: () => t("sidebar.module_lark"),
  description: () => t("sidebar.module_lark_hint"),
  routes: [{ base: "messages", title: () => t("app.title_messages") }],
  navItems: [{
    key: "messages", path: "/messages", icon: "chat", label: () => t("sidebar.nav_messages"), color: "green", after: "inbox",
    shown: {
      get: () => getMessagesHome(),
      subscribe: (l) => messagesHomeShown.subscribe(l),
    },
  }],
  settingsRows: ["connectors.lark"],
  i18nNamespaces: ["lark-chats", "lark-homeswitch", "lark-messages"],
  locales: byLanguage(import.meta.glob<CatalogModule>("../../i18n/locales/*/_meta.json", { query: "?catalog=module-lark" })),
  load: () => import("./lark-code").then((m) => m.code),
};
