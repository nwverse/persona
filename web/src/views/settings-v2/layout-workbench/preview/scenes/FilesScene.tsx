// Pure Files & Workspace preview scene for InterfaceLayoutPreview (lazy-loaded on scene selection).
// Composes real presentational Files atoms (FilesBreadcrumbSegmentFace, FilesEntryRowAtom), IconButton, Menu, and Pill.
import { useRef, type MouseEvent } from "react";
import { t } from "../../../../../i18n";
import { IconButton, Menu, Pill, useMenu } from "../../../../../ui/atoms";
import { Icon } from "../../../../../ui/icons";
import {
  FILE_BROWSER_COPY_PATH,
  FILE_BROWSER_COPY_TO,
  FILE_BROWSER_DELETE,
  FILE_BROWSER_DOWNLOAD,
  FILE_BROWSER_MOVE,
  FILE_BROWSER_OPEN,
  FILE_BROWSER_RENAME,
} from "../../../../session/files/file-browser-toolbar-placements";
import {
  filesBreadcrumbChipClass,
  FilesBreadcrumbSegmentFace,
  FilesEntryRowAtom,
  filesPathBarClass,
} from "../../../../session/files/FilesAtoms";
import {
  createPickItem,
  makeMenuItems,
  PreviewZone,
  visibleForBar,
  type PreviewSceneCommonProps,
} from "../previewShared";

const SAMPLE_SEGMENTS = [
  { path: "/home/workspace", title: "Home", home: true },
  { path: "/home/workspace/persona", title: "persona", isSession: true },
  { path: "/home/workspace/persona/notes", title: "notes" },
] as const;

const SAMPLE_FILE_NAME = "release-plan.md";

// Operations drawn in each file row's own menu (`FileOps.rowItems`).
// `core/files.copy-path` is also listed in the browser toolbar's More menu whenever not hidden (`FilesPanel.tsx`).
const FILE_ROW_ACTION_IDS = new Set<string>([
  FILE_BROWSER_OPEN,
  FILE_BROWSER_DOWNLOAD,
  FILE_BROWSER_RENAME,
  FILE_BROWSER_MOVE,
  FILE_BROWSER_COPY_TO,
  FILE_BROWSER_COPY_PATH,
  FILE_BROWSER_DELETE,
]);

export function FilesScene({
  formFactor,
  regionsById,
  activeRegionId,
  focusedItemId,
  showHidden,
  onSelectZone,
  onSelectItem,
}: PreviewSceneCommonProps) {
  const fileBrowserMoreMenu = useMenu();
  const fileRowRef = useRef<HTMLDivElement>(null);
  const workspaceTabsMoreMenu = useMenu();
  const fileMoreMenu = useMenu();

  const fileBrowserRegion = regionsById.get("core/files.browser-toolbar")!;
  const workspaceTabsRegion = regionsById.get("core/files.workspace-tabs")!;
  const fileToolbarRegion = regionsById.get("core/files.preview-toolbar")!;
  const filePreviewRegion = regionsById.get("core/files.preview")!;
  const pickItem = createPickItem(onSelectItem);

  const workspaceTabsSplit = visibleForBar(workspaceTabsRegion.items, showHidden, workspaceTabsRegion.limit);
  const workspaceTabsMoreItems = makeMenuItems(
    "core/files.workspace-tabs",
    workspaceTabsSplit.overflow,
    onSelectItem,
    workspaceTabsMoreMenu.anchor,
  );
  const fileBrowserSplit = visibleForBar(
    fileBrowserRegion.items.filter((entry) => !FILE_ROW_ACTION_IDS.has(entry.item.id)),
    showHidden,
    fileBrowserRegion.limit,
  );
  const copyPathEntry = fileBrowserRegion.items.find(
    (entry) => entry.item.id === FILE_BROWSER_COPY_PATH && (entry.visibility !== "hidden" || showHidden),
  );
  const fileBrowserToolbarMoreItems = makeMenuItems(
    "core/files.browser-toolbar",
    copyPathEntry ? [...fileBrowserSplit.overflow, copyPathEntry] : fileBrowserSplit.overflow,
    onSelectItem,
    fileBrowserMoreMenu.anchor,
  );
  const fileRowMenuItems = makeMenuItems(
    "core/files.browser-toolbar",
    fileBrowserRegion.items.filter(
      (entry) => FILE_ROW_ACTION_IDS.has(entry.item.id) && (entry.visibility !== "hidden" || showHidden),
    ),
    onSelectItem,
    fileBrowserMoreMenu.anchor,
  );
  const rowMenuOpen = Boolean(fileBrowserMoreMenu.anchor && fileRowRef.current?.contains(fileBrowserMoreMenu.anchor));
  const fileBrowserMoreItems = rowMenuOpen ? fileRowMenuItems : fileBrowserToolbarMoreItems;
  const toggleExpanded = (e: MouseEvent<HTMLElement>) => {
    e.stopPropagation();
    onSelectZone("core/files.browser-toolbar", null);
    fileBrowserMoreMenu.openAt(rowMenuOpen ? null : e.currentTarget);
  };
  // Only the six FileView header actions participate in the preview limit. Port, archive download,
  // archive filter and browser sign-ins are independent tail controls in `projectFilePreviewToolbar`.
  const FILE_PREVIEW_TAIL_IDS = new Set([
    "core/files.preview-port",
    "core/files.archive-entry-download",
    "core/files.archive-filter",
    "core/files.preview-signins",
  ]);
  const fileToolbarSplit = visibleForBar(
    fileToolbarRegion.items, showHidden, fileToolbarRegion.limit, FILE_PREVIEW_TAIL_IDS,
  );
  const fileMoreItems = makeMenuItems(
    "core/files.preview-toolbar",
    fileToolbarSplit.overflow,
    onSelectItem,
    fileMoreMenu.anchor,
  );

  return (
    <div className="flex h-full min-h-0 flex-col bg-page">
      <div className="flex shrink-0 flex-wrap items-center justify-between gap-1.5 border-b border-line bg-inset px-3 py-1.5">
        <PreviewZone
          regionId="core/files.workspace-tabs"
          activeRegionId={activeRegionId}
          focusedItemId={focusedItemId}
          onSelectZone={onSelectZone}
          className="inline-flex min-w-0 flex-wrap items-center gap-0.5"
        >
          {workspaceTabsSplit.exposed.map((entry) => (
            <div
              key={entry.item.id}
              data-ui-placement={entry.item.id}
              data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
              data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
              onClick={pickItem("core/files.workspace-tabs", entry.item.id)}
            >
              <IconButton icon={entry.item.icon} label={t(entry.item.titleKey)} size={24} iconSize={12} onClick={() => {}} />
            </div>
          ))}
          {workspaceTabsMoreItems.length > 0 && (
            <>
              <IconButton
                icon="more"
                label={t("settings-ui-layout.item_header_more")}
                size={24}
                iconSize={12}
                active={Boolean(workspaceTabsMoreMenu.anchor)}
                onClick={(e) => {
                  e.stopPropagation();
                  onSelectZone("core/files.workspace-tabs", null);
                  workspaceTabsMoreMenu.open(e);
                }}
              />
              {workspaceTabsMoreMenu.anchor && (
                <Menu
                  anchor={workspaceTabsMoreMenu.anchor}
                  onClose={workspaceTabsMoreMenu.close}
                  align="right"
                  width={196}
                  items={workspaceTabsMoreItems}
                />
              )}
            </>
          )}
        </PreviewZone>
        <PreviewZone
          regionId="core/files.browser-toolbar"
          activeRegionId={activeRegionId}
          focusedItemId={focusedItemId}
          onSelectZone={onSelectZone}
          className="inline-flex shrink-0 flex-nowrap items-center gap-0.5"
        >
          {fileBrowserSplit.exposed.map((entry) => (
            <div
              key={entry.item.id}
              data-ui-placement={entry.item.id}
              data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
              data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
              onClick={pickItem("core/files.browser-toolbar", entry.item.id)}
            >
              <IconButton icon={entry.item.icon} label={t(entry.item.titleKey)} size={24} iconSize={12} onClick={() => {}} />
            </div>
          ))}
          {fileBrowserMoreItems.length > 0 && (
            <>
              {fileBrowserToolbarMoreItems.length > 0 && (
                <IconButton
                  icon="more"
                  label={t("settings-ui-layout.item_header_more")}
                  size={24}
                  iconSize={12}
                  active={Boolean(fileBrowserMoreMenu.anchor && !rowMenuOpen)}
                  onClick={(e) => {
                    e.stopPropagation();
                    onSelectZone("core/files.browser-toolbar", null);
                    fileBrowserMoreMenu.open(e);
                  }}
                />
              )}
              {fileBrowserMoreMenu.anchor && (
                <Menu
                  anchor={fileBrowserMoreMenu.anchor}
                  onClose={fileBrowserMoreMenu.close}
                  align={rowMenuOpen ? "left" : "right"}
                  width={196}
                  items={fileBrowserMoreItems}
                />
              )}
            </>
          )}
        </PreviewZone>
      </div>

      <div className={filesPathBarClass(formFactor === "compact")} aria-hidden="true">
        <div className="flex min-w-0 flex-1 items-center gap-0.5 overflow-x-auto scrollbar-none">
          {SAMPLE_SEGMENTS.map((s, i) => {
            const current = i === SAMPLE_SEGMENTS.length - 1;
            return (
              <span key={s.path} className="flex shrink-0 items-center gap-0.5">
                {i > 0 && <Icon name="chevronRight" size={11} stroke={2.2} className="shrink-0 text-ink-3" />}
                <span className={filesBreadcrumbChipClass(current)}>
                  <FilesBreadcrumbSegmentFace
                    title={s.title}
                    home={"home" in s && s.home}
                    isSession={"isSession" in s && s.isSession}
                    sessionBadgeLabel={t("files-nav.session")}
                  />
                </span>
              </span>
            );
          })}
        </div>
      </div>

      <div className="flex h-12 shrink-0 flex-nowrap items-center justify-between gap-2 border-b border-line px-3">
        <div className="flex min-w-0 flex-1 items-center gap-1.5">
          {formFactor === "compact" && (
            <IconButton icon="chevronLeft" label={t("settings.back")} onClick={() => {}} />
          )}
          <Icon name="file" size={14} className="shrink-0 text-ink-3" />
          <span className="truncate text-label font-medium text-ink">notes/release-plan.md</span>
        </div>
        <PreviewZone
          regionId="core/files.preview-toolbar"
          activeRegionId={activeRegionId}
          focusedItemId={focusedItemId}
          onSelectZone={onSelectZone}
          className="inline-flex shrink-0 flex-nowrap items-center gap-0.5"
        >
          {fileToolbarSplit.exposed.map((entry) => (
            <div
              key={entry.item.id}
              data-ui-placement={entry.item.id}
              data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
              data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
              onClick={pickItem("core/files.preview-toolbar", entry.item.id)}
            >
              <IconButton icon={entry.item.icon} label={t(entry.item.titleKey)} size={26} iconSize={13} onClick={() => {}} />
            </div>
          ))}
          {fileMoreItems.length > 0 && (
            <>
              <IconButton
                icon="more"
                label={t("settings-ui-layout.item_header_more")}
                size={26}
                iconSize={13}
                active={Boolean(fileMoreMenu.anchor)}
                onClick={(e) => {
                  e.stopPropagation();
                  onSelectZone("core/files.preview-toolbar", null);
                  fileMoreMenu.open(e);
                }}
              />
              {fileMoreMenu.anchor && (
                <Menu
                  anchor={fileMoreMenu.anchor}
                  onClose={fileMoreMenu.close}
                  align="right"
                  width={196}
                  items={fileMoreItems}
                />
              )}
            </>
          )}
        </PreviewZone>
      </div>

      <div className="flex min-h-0 flex-1 overflow-hidden">
        {formFactor === "regular" && (
          <div className="flex w-44 shrink-0 flex-col gap-0.5 border-r border-line bg-inset p-2">
            <FilesEntryRowAtom name="docs" dir gitMark="M" />
            <div
              ref={fileRowRef}
              onContextMenu={
                fileRowMenuItems.length > 0
                  ? (e) => {
                      e.preventDefault();
                      onSelectZone("core/files.browser-toolbar", null);
                      fileBrowserMoreMenu.openAt(e.currentTarget);
                    }
                  : undefined
              }
            >
              <FilesEntryRowAtom
                name={SAMPLE_FILE_NAME}
                meta="4.2 KB"
                gitMark="M"
                active
                trailing={
                  fileRowMenuItems.length > 0 ? (
                    <IconButton
                      icon="more"
                      label={t("files-ops.row_more", { name: SAMPLE_FILE_NAME })}
                      size={22}
                      iconSize={12}
                      active={rowMenuOpen}
                      onClick={toggleExpanded}
                    />
                  ) : undefined
                }
              />
            </div>
            <FilesEntryRowAtom name="README.md" meta="1.8 KB" />
          </div>
        )}
        <PreviewZone
          regionId="core/files.preview"
          leftOut={filePreviewRegion.leftOut}
          activeRegionId={activeRegionId}
          focusedItemId={focusedItemId}
          onSelectZone={onSelectZone}
          className="flex min-h-0 flex-1 flex-col gap-3 overflow-y-auto p-4"
        >
          {!filePreviewRegion.leftOut && filePreviewRegion.variant !== "default" && (
            <div className="flex items-center gap-1.5">
              <Pill tone="accent" size="sm">
                <Icon name="sparkles" size={11} className="mr-1 shrink-0" />
                {t(
                  filePreviewRegion.variant === "outline"
                    ? "settings-ui-layout.ribbon_preview_outline"
                    : "settings-ui-layout.ribbon_preview_enhanced",
                )}
              </Pill>
            </div>
          )}
          <h4 className="m-0 text-base font-semibold text-ink">{t("settings-ui-layout.sample_header_title")}</h4>
          <p className="m-0 text-label leading-relaxed text-ink-2">{t("settings-ui-layout.sample_assistant_lead")}</p>
          <div className="flex flex-col gap-2 rounded-card border border-line bg-inset p-3 text-label text-ink">
            <div>1. {t("settings-ui-layout.sample_assistant_bullet_1")}</div>
            <div>2. {t("settings-ui-layout.sample_assistant_bullet_2")}</div>
          </div>
        </PreviewZone>
      </div>
    </div>
  );
}
