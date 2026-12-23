// Shared lightweight search index & scoring for both the Scheme A Two-Pane directory
// and the Fullscreen Visual Canvas search dropdown (#39408).
// Consumes only lightweight catalog / resolved layout / sidebar metadata — NEVER imports preview scenes.
import { t } from "../../../i18n";
import { DEFAULT_ROW_DISPLAY } from "../../../lib/sidebar-display";
import type { PublicPlacements } from "../../../lib/ui-placements-client";
import type { IconName } from "../../../ui/icons";
import { COMPOSER_SAVED_PROMPTS_REGION } from "../../chat/composer-saved-prompt-placements";
import type { WorkbenchPlatform, WorkbenchScene } from "../interface-layout-catalog";
import { navPagePlacementId } from "./preview/previewShared";
import type { WorkbenchLayout } from "./useWorkbenchLayout";
import type { PreviewHost } from "./useWorkbenchNavigation";
import { SIDEBAR_ROW_META_DESCRIPTORS, type useWorkbenchSidebar } from "./useWorkbenchSidebar";

type WorkbenchSidebar = ReturnType<typeof useWorkbenchSidebar>;

export type SearchStatus = "visible" | "more" | "hidden" | "local_hidden" | "protected";
export type SearchKind = "control" | "page" | "extension" | "prompt" | "region";

export interface SearchEntry {
  key: string;
  kind: SearchKind;
  regionId: string;
  itemId?: string;
  title: string;
  subtitle: string;
  scene: WorkbenchScene;
  icon: IconName;
  status: SearchStatus;
  supportedHosts: readonly WorkbenchPlatform[];
  supportedOnPreviewHost: boolean;
  searchText: string;
  aliasText: string;
}

export const KNOWN_HOSTS: readonly WorkbenchPlatform[] = ["web", "ios", "android", "harmony", "macos"];

/** Trilingual everyday search-matching keywords (search input matching data, not rendered UI text). */
export const ENTRY_ALIASES: Readonly<Record<string, string>> = {
  "core/composer.context-meter": "上下文 token tokens 百分比 进度条 环形 余量 容量 窗口 context percentage percent ring bar meter capacity コンテキスト トークン パーセント リング", // i18n-ignore
  "core/composer.status-workspace": "分支 git 工作区 仓库 目录 branch repo repository workspace ブランチ リポジトリ ワークスペース", // i18n-ignore
  "core/composer.status-quota": "额度 配额 用量 费用 余额 quota usage limit cost billing 使用量 残高 クォータ", // i18n-ignore
  "core/composer.status-source": "来源 引擎 运行时 模型来源 source runtime provider engine ソース プロバイダ", // i18n-ignore
  "core/composer.open-attachments": "附件 加号 文件 图片 命令 attach attachment plus upload file 添付 プラス ファイル", // i18n-ignore
  "core/composer.add-files": "附件 上传 图片 文件 attach upload image photo file 添付 画像 アップロード", // i18n-ignore
  "core/composer.permission-mode": "权限 审批 安全 自动批准 permission approval safety mode 権限 承認", // i18n-ignore
  "core/composer.model": "模型 切换模型 llm model ai claude codex gemini モデル", // i18n-ignore
  "core/composer.plan-mode": "计划 规划 方案 plan planning プラン", // i18n-ignore
  "module/voice/dictation": "语音 听写 麦克风 说话 voice dictation mic microphone speech 音声 マイク", // i18n-ignore
  "module/voice/call": "语音 通话 打电话 实时语音 voice call live talk 音声通話 電話", // i18n-ignore
  "module/recording/online-meetings": "会议 在线会议 录音 纪要 meeting online recording オンライン会議 録音", // i18n-ignore
  "module/health/starter-prompts": "健康 引导 提示词 health starter prompts ヘルス", // i18n-ignore
  "module/health/starter-retry": "健康 重试 health retry ヘルス", // i18n-ignore
  "core/composer.reference-workspace": "引用 工作区 reference workspace ワークスペース", // i18n-ignore
  "core/composer.reference-repository": "引用 仓库 代码库 reference repository git リポジトリ", // i18n-ignore
  "core/composer.reference-role": "引用 角色 reference role ロール", // i18n-ignore
  "core/composer.reference-direction": "引用 方向 reference direction ディレクション", // i18n-ignore
  "core/files.touched-only": "改动 变更 文件 touched modified changed files 変更ファイル", // i18n-ignore
  "core/conversation.tasks": "任务 待办 task tasks todo todos タスク", // i18n-ignore
  "core/conversation.share": "分享 链接 导出 share link 共有", // i18n-ignore
  "core/conversation.compact": "压缩 上下文 总结 compact summarize context 要約 圧縮", // i18n-ignore
  "core/conversation.clear": "清空 上下文 重来 clear reset context クリア", // i18n-ignore
  "core/navigation.sidebar-quota": "额度 配额 用量 费用 quota usage cost 使用量", // i18n-ignore
  "core/navigation.conversation-row-machine": "机器 电脑 设备 主机 machine computer host device マシン", // i18n-ignore
  "core/navigation.conversation-row-origin": "来源 标记 分支来源 origin source badge ソース", // i18n-ignore
  "core/navigation.conversation-row-timestamp": "时间 时间戳 日期 time timestamp date 時刻", // i18n-ignore
  "core/navigation.conversation-row-secondary-hints": "提示 次级提示 副标题 摘要 hint subtitle secondary ヒント", // i18n-ignore
  "core/navigation.conversation-row-direction-badge": "方向 标识 徽标 靶心 direction badge target indicator ディレクション バッジ", // i18n-ignore
  "core/navigation.phone-messages": "手机 底部 标签栏 消息 tab mobile phone messages タブ", // i18n-ignore
  "core/navigation.phone-external-chats": "手机 底部 标签栏 外部会话 群聊 tab mobile phone external タブ", // i18n-ignore
  "core/message.usage": "用量 token tokens 费用 额度 usage cost 使用量 トークン", // i18n-ignore
};

export const REGION_ALIASES: Readonly<Record<string, string>> = {
  "core/composer.actions": "输入框 状态栏 底栏 composer status bar input 入力欄 ステータスバー", // i18n-ignore
  "core/composer.status-bar": "状态栏 底栏 分支 额度 status bar branch quota", // i18n-ignore
  "core/conversation.header": "顶栏 标题栏 header topbar ヘッダー", // i18n-ignore
  "core/navigation.sidebar-pages": "侧栏 侧边栏 功能页 导航 扩展 sidebar pages extension サイドバー", // i18n-ignore
  "core/navigation.mobile-tab-bar": "手机 底部 标签栏 mobile phone tab bar タブバー", // i18n-ignore
  "core/message.footer": "消息 底栏 回复 message footer メッセージ", // i18n-ignore
  "core/agents.launch-bar": "新建 agent 启动栏 launch bar 电脑 工作区 引擎", // i18n-ignore
};

const HIDDEN_KEYWORDS = "隐藏 已隐藏 仅本机隐藏 hidden omitted masked 非表示 隠す"; // i18n-ignore
const NAV_PAGE_KEYWORDS = "侧栏 页面 导航 sidebar page nav サイドバー"; // i18n-ignore
const EXTENSION_PAGE_KEYWORDS = "扩展 extension 拡張"; // i18n-ignore
const SAVED_PROMPT_KEYWORDS = "提示词 快捷指令 prompt slash saved プロンプト"; // i18n-ignore

export function isEditableTarget(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false;
  const tag = target.tagName;
  return tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT" || target.isContentEditable;
}

export function collectServerHostsByEntry(snapshot: PublicPlacements | undefined): Map<string, readonly WorkbenchPlatform[]> {
  const byKey = new Map<string, Set<WorkbenchPlatform>>();
  if (!snapshot) return new Map();

  const record = (regionId: string, entryId: string, hosts: readonly string[] | undefined) => {
    if (!hosts?.length) return;
    const mapKey = `${regionId}::${entryId}`;
    let set = byKey.get(mapKey);
    if (!set) {
      set = new Set();
      byKey.set(mapKey, set);
    }
    for (const host of hosts) {
      if ((KNOWN_HOSTS as readonly string[]).includes(host)) {
        set.add(host as WorkbenchPlatform);
      }
    }
  };

  for (const bucket of snapshot.recommendation.baseline) {
    for (const entry of bucket.entries ?? []) {
      record(bucket.region_id, entry.id, entry.binding?.hosts);
    }
  }
  for (const bucket of snapshot.layout.baseline) {
    for (const entry of bucket.entries ?? []) {
      record(bucket.region_id, entry.id, entry.binding?.hosts);
    }
  }

  const out = new Map<string, readonly WorkbenchPlatform[]>();
  for (const [k, set] of byKey) {
    out.set(k, KNOWN_HOSTS.filter((h) => set.has(h)));
  }
  return out;
}

export function scoreSearchEntry(entry: SearchEntry, tokens: readonly string[]): number {
  let score = 0;
  const titleLower = entry.title.toLowerCase();
  const aliasLower = entry.aliasText;
  const allLower = entry.searchText;

  for (const token of tokens) {
    if (titleLower === token) score += 100;
    else if (titleLower.startsWith(token)) score += 60;
    else if (titleLower.includes(token)) score += 40;
    else if (aliasLower.includes(token)) score += 32;
    else if (allLower.includes(token)) score += 14;
    else return -1;
  }

  if (entry.kind === "control" || entry.kind === "page" || entry.kind === "extension") score += 6;
  if (entry.status === "hidden" || entry.status === "local_hidden") score += 3;
  return score;
}

export function buildWorkbenchSearchEntries({
  layout,
  sidebar,
  previewHost,
  serverHostsByEntry,
}: {
  layout: Pick<WorkbenchLayout, "visibleRegions" | "privateResolved" | "assistantName">;
  sidebar: Pick<WorkbenchSidebar, "purePages" | "navArrangement" | "sharedOmittedEntries" | "localHiddenPageEntries" | "localRowDisplay">;
  previewHost: PreviewHost;
  serverHostsByEntry: ReadonlyMap<string, readonly WorkbenchPlatform[]>;
}): SearchEntry[] {
  const { visibleRegions, privateResolved, assistantName } = layout;
  const { purePages, navArrangement, sharedOmittedEntries, localHiddenPageEntries, localRowDisplay } = sidebar;

  const list: SearchEntry[] = [];
  const localRowByPlacementId = new Map(
    SIDEBAR_ROW_META_DESCRIPTORS.map((desc) => [
      desc.placementId,
      DEFAULT_ROW_DISPLAY[desc.key] && !localRowDisplay[desc.key],
    ]),
  );

  const hostSupported = (hosts: readonly WorkbenchPlatform[], host: PreviewHost) => hosts.includes(host);

  // 1. Public controls + regions (already module-gated via layout.visibleRegions)
  for (const resolved of visibleRegions) {
    const { region, items } = resolved;
    const regionTitle = t(region.titleKey);
    const sceneLabel = t(`settings-ui-layout.scene_${region.scene}`);
    const regionAliases = REGION_ALIASES[region.id] ?? "";

    const regionHostSet = new Set<WorkbenchPlatform>();
    for (const entry of items) {
      const serverHosts = serverHostsByEntry.get(`${region.id}::${entry.item.id}`);
      if (serverHosts?.length) {
        for (const h of serverHosts) regionHostSet.add(h);
      }
    }
    const regionHosts: readonly WorkbenchPlatform[] =
      regionHostSet.size > 0 ? KNOWN_HOSTS.filter((h) => regionHostSet.has(h)) : region.clients;

    const regionHasHidden = items.some((e) => e.visibility === "hidden");
    list.push({
      key: `region:${region.id}`,
      kind: "region",
      regionId: region.id,
      title: regionTitle,
      subtitle: sceneLabel,
      scene: region.scene,
      icon: region.icon,
      status: regionHasHidden ? "hidden" : "visible",
      supportedHosts: regionHosts,
      supportedOnPreviewHost: hostSupported(regionHosts, previewHost),
      aliasText: regionAliases.toLowerCase(),
      searchText: `${regionTitle} ${t(region.descKey)} ${sceneLabel} ${regionAliases}`.toLowerCase(),
    });

    if (region.containerKind === "grouped_nav") continue;

    for (const entry of items) {
      const { item, visibility, source } = entry;
      const title = t(item.titleKey);
      const desc = t(item.descKey);
      const localMasked = localRowByPlacementId.get(item.id) === true;
      const status: SearchStatus =
        source === "protected" || item.visibilityLocked
          ? "protected"
          : visibility === "hidden"
            ? "hidden"
            : localMasked
              ? "local_hidden"
              : visibility === "more"
                ? "more"
                : "visible";
      const serverHosts = serverHostsByEntry.get(`${region.id}::${item.id}`);
      const supportedHosts = serverHosts && serverHosts.length > 0 ? serverHosts : region.clients;
      const aliases = `${ENTRY_ALIASES[item.id] ?? ""} ${regionAliases}`.trim();
      const hiddenWords = status === "hidden" || status === "local_hidden" ? ` ${HIDDEN_KEYWORDS}` : "";

      list.push({
        key: `control:${region.id}:${item.id}`,
        kind: "control",
        regionId: region.id,
        itemId: item.id,
        title,
        subtitle: `${regionTitle} · ${sceneLabel}`,
        scene: region.scene,
        icon: item.icon,
        status,
        supportedHosts,
        supportedOnPreviewHost: hostSupported(supportedHosts, previewHost),
        aliasText: `${aliases}${hiddenWords}`.toLowerCase(),
        searchText: `${title} ${desc} ${regionTitle} ${sceneLabel} ${aliases}${hiddenWords}`.toLowerCase(),
      });
    }
  }

  // 2. Sidebar pages & dynamic extension pages (including shared-omitted and browser-local hidden pages)
  const navRegionTitle = t("settings-ui-layout.slot_sidebar_nav");
  const chatSceneLabel = t("settings-ui-layout.scene_chat");
  const morePageKeys = new Set(navArrangement.more.map((p) => p.k));
  const sharedOmittedKeys = new Set(sharedOmittedEntries.map((e) => e.page.k));
  const localHiddenKeys = new Set(localHiddenPageEntries.map((e) => e.page.k));
  const seenNavKeys = new Set<string>();

  const allNavPages = [
    ...purePages,
    ...sharedOmittedEntries.map((e) => e.page),
    ...localHiddenPageEntries.map((e) => e.page),
  ];

  for (const page of allNavPages) {
    if (seenNavKeys.has(page.k)) continue;
    seenNavKeys.add(page.k);
    const isExt = page.k.startsWith("p:");
    const extSlug = isExt ? page.k.slice(2).replace(/[/:_-]+/g, " ") : "";
    const isSharedHidden = sharedOmittedKeys.has(page.k);
    const isLocalHidden = localHiddenKeys.has(page.k);
    const status: SearchStatus = isSharedHidden
      ? "hidden"
      : isLocalHidden
        ? "local_hidden"
        : morePageKeys.has(page.k)
          ? "more"
          : "visible";
    const navHosts: readonly WorkbenchPlatform[] = isExt ? ["web"] : ["web", "ios", "android", "harmony"];
    const hiddenWords = isSharedHidden || isLocalHidden ? ` ${HIDDEN_KEYWORDS}` : "";
    const extWords = isExt ? ` ${EXTENSION_PAGE_KEYWORDS} ${extSlug}` : "";
    const aliasStr = `${NAV_PAGE_KEYWORDS}${extWords}${hiddenWords}`;

    list.push({
      key: `nav:${page.k}`,
      kind: isExt ? "extension" : "page",
      regionId: "core/navigation.sidebar-pages",
      itemId: navPagePlacementId(page.k),
      title: page.label,
      subtitle: `${navRegionTitle} · ${chatSceneLabel}`,
      scene: "chat",
      icon: page.icon,
      status,
      supportedHosts: navHosts,
      supportedOnPreviewHost: hostSupported(navHosts, previewHost),
      aliasText: aliasStr.toLowerCase(),
      searchText: `${page.label} ${page.short ?? ""} ${page.k} ${navRegionTitle} ${aliasStr}`.toLowerCase(),
    });
  }

  // 3. Assistant-private Saved Prompts
  const promptRegionTitle = t("settings-ui-layout.slot_composer_saved_prompts");
  list.push({
    key: `region:${COMPOSER_SAVED_PROMPTS_REGION}`,
    kind: "region",
    regionId: COMPOSER_SAVED_PROMPTS_REGION,
    title: promptRegionTitle,
    subtitle: chatSceneLabel,
    scene: "chat",
    icon: "spark",
    status: privateResolved.items.some((p) => p.visibility === "hidden") ? "hidden" : "visible",
    supportedHosts: ["web"],
    supportedOnPreviewHost: previewHost === "web",
    aliasText: `${SAVED_PROMPT_KEYWORDS} ${assistantName}`.toLowerCase(),
    searchText: `${promptRegionTitle} ${SAVED_PROMPT_KEYWORDS} ${assistantName}`.toLowerCase(),
  });

  if (privateResolved.items.length > 0) {
    for (const prompt of privateResolved.items) {
      const displayName = prompt.name ? `/${prompt.name}` : prompt.promptId;
      const status: SearchStatus =
        prompt.visibility === "hidden" ? "hidden" : prompt.visibility === "more" ? "more" : "visible";
      const hiddenWords = status === "hidden" ? ` ${HIDDEN_KEYWORDS}` : "";
      const aliasStr = `${SAVED_PROMPT_KEYWORDS} ${assistantName}${hiddenWords}`;
      list.push({
        key: `prompt:${prompt.id}`,
        kind: "prompt",
        regionId: COMPOSER_SAVED_PROMPTS_REGION,
        itemId: prompt.id,
        title: displayName,
        subtitle: `${promptRegionTitle} · ${chatSceneLabel}`,
        scene: "chat",
        icon: "spark",
        status,
        supportedHosts: ["web"],
        supportedOnPreviewHost: previewHost === "web",
        aliasText: aliasStr.toLowerCase(),
        searchText: `${displayName} ${prompt.text} ${promptRegionTitle} ${aliasStr}`.toLowerCase(),
      });
    }
  }

  return list;
}
