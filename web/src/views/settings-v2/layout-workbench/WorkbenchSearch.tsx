// Lightweight control, page, extension, and hidden-item search for the Fullscreen Visual Canvas (#28869 Phase 12-1).
// Consumes only shared lightweight search index metadata — NEVER imports preview scenes.
import { useCallback, useEffect, useMemo, useRef, useState, type KeyboardEvent as ReactKeyboardEvent } from "react";
import { t } from "../../../i18n";
import { Icon } from "../../../ui/icons";
import { COMPOSER_SAVED_PROMPTS_REGION } from "../../chat/composer-saved-prompt-placements";
import { WORKBENCH_DOMAINS } from "../interface-layout-catalog";
import type { WorkbenchController } from "./useWorkbenchController";
import { formatClients } from "./workbenchFormatters";
import {
  buildWorkbenchSearchEntries,
  collectServerHostsByEntry,
  isEditableTarget,
  scoreSearchEntry,
  type SearchEntry,
  type SearchStatus,
} from "./workbenchSearchIndex";

export interface WorkbenchSearchProps {
  controller: WorkbenchController;
}

export function WorkbenchSearch({ controller }: WorkbenchSearchProps) {
  const { navigation, layout, sidebar } = controller;
  const { previewHost, locateTarget, focusRegion } = navigation;
  const { snapshot, activeRegion, visibleRegions } = layout;

  const [query, setQuery] = useState("");
  const [open, setOpen] = useState(false);
  const [browseTab, setBrowseTab] = useState<"all" | "regions" | "hidden">("all");
  const [activeIndex, setActiveIndex] = useState(0);

  const onlyHidden = browseTab === "hidden";
  const showingRegionsDirectory = !query.trim() && browseTab === "regions";

  const wrapRef = useRef<HTMLDivElement>(null);
  const inputRef = useRef<HTMLInputElement>(null);

  const serverHostsByEntry = useMemo(() => collectServerHostsByEntry(snapshot), [snapshot]);

  const entries = useMemo<SearchEntry[]>(
    () =>
      buildWorkbenchSearchEntries({
        layout,
        sidebar,
        previewHost,
        serverHostsByEntry,
      }).filter((e) => e.key !== `region:${COMPOSER_SAVED_PROMPTS_REGION}`),
    [layout, previewHost, serverHostsByEntry, sidebar],
  );

  const hiddenEntriesCount = useMemo(
    () =>
      entries.filter((e) => e.kind !== "region" && (e.status === "hidden" || e.status === "local_hidden")).length,
    [entries],
  );

  const results = useMemo<SearchEntry[]>(() => {
    const trimmed = query.trim().toLowerCase();
    const base = onlyHidden
      ? entries.filter((e) => e.kind !== "region" && (e.status === "hidden" || e.status === "local_hidden"))
      : entries;

    if (!trimmed) {
      // Show helpful quick-jump set: hidden items first if any, then high-frequency controls.
      const prioritized = base.filter(
        (e) =>
          e.status === "hidden" ||
          e.status === "local_hidden" ||
          e.itemId === "core/composer.context-meter" ||
          e.itemId === "core/composer.model" ||
          e.itemId === "core/composer.status-workspace" ||
          e.itemId === "core/composer.status-quota" ||
          e.itemId === "core/composer.permission-mode" ||
          e.itemId === "core/conversation.tasks" ||
          e.kind === "extension",
      );
      return (prioritized.length ? prioritized : base).slice(0, 12);
    }

    const tokens = trimmed.split(/\s+/).filter(Boolean);
    const scored: { entry: SearchEntry; score: number }[] = [];
    for (const entry of base) {
      const s = scoreSearchEntry(entry, tokens);
      if (s >= 0) scored.push({ entry, score: s });
    }
    scored.sort((a, b) => b.score - a.score || a.entry.title.localeCompare(b.entry.title));
    return scored.slice(0, 16).map((row) => row.entry);
  }, [entries, onlyHidden, query]);

  useEffect(() => {
    setActiveIndex(0);
  }, [query, browseTab, open]);

  // Global `/` shortcut to focus workbench search without hijacking active form inputs.
  // SettingsV2Shell registers an earlier capture-phase `/` listener on window that moves focus to its
  // sidebar search box without stopping propagation; when the keydown originated on a non-editable
  // target and that capture listener moved focus away, reclaim focus for the workbench search input.
  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key !== "/" || e.metaKey || e.ctrlKey || e.altKey || e.isComposing) return;
      if (isEditableTarget(e.target)) return;
      const active = document.activeElement;
      const reclaimedFromShellSearch =
        e.defaultPrevented &&
        active instanceof HTMLInputElement &&
        active !== inputRef.current &&
        !wrapRef.current?.contains(active);
      if (isEditableTarget(active) && !reclaimedFromShellSearch) return;
      if (!inputRef.current) return;
      e.preventDefault();
      inputRef.current.focus();
      setOpen(true);
    };
    const onPointerDown = (e: PointerEvent) => {
      const target = e.target as Node | null;
      if (open && wrapRef.current && target && !wrapRef.current.contains(target)) {
        setOpen(false);
      }
    };
    window.addEventListener("keydown", onKeyDown);
    window.addEventListener("pointerdown", onPointerDown);
    return () => {
      window.removeEventListener("keydown", onKeyDown);
      window.removeEventListener("pointerdown", onPointerDown);
    };
  }, [open]);

  const handlePick = useCallback(
    (entry: SearchEntry) => {
      setOpen(false);
      setQuery("");
      inputRef.current?.blur();
      locateTarget({
        regionId: entry.regionId,
        itemId: entry.itemId,
        isHidden: entry.status === "hidden" || entry.status === "local_hidden",
      });
    },
    [locateTarget],
  );

  const handleInputKeyDown = (e: ReactKeyboardEvent<HTMLInputElement>) => {
    if (e.key === "ArrowDown") {
      e.preventDefault();
      setOpen(true);
      setActiveIndex((idx) => (results.length ? (idx + 1) % results.length : 0));
    } else if (e.key === "ArrowUp") {
      e.preventDefault();
      setOpen(true);
      setActiveIndex((idx) => (results.length ? (idx - 1 + results.length) % results.length : 0));
    } else if (e.key === "Enter") {
      if (open && results[activeIndex]) {
        e.preventDefault();
        handlePick(results[activeIndex]!);
      }
    } else if (e.key === "Escape") {
      e.preventDefault();
      e.stopPropagation();
      if (query) {
        setQuery("");
      } else {
        setOpen(false);
        inputRef.current?.blur();
      }
    }
  };

  const statusBadgeOf = (status: SearchStatus): { label: string; tone: "hidden" | "local" | "muted" } | null => {
    switch (status) {
      case "hidden":
        return { label: t("settings-ui-layout.search_status_hidden"), tone: "hidden" };
      case "local_hidden":
        return { label: t("settings-ui-layout.search_status_local_hidden"), tone: "local" };
      case "more":
        return { label: t("settings-ui-layout.search_status_more"), tone: "muted" };
      case "protected":
        return { label: t("settings-ui-layout.protected_short"), tone: "muted" };
      default:
        return null;
    }
  };

  return (
    <div className="uil-search-wrap" ref={wrapRef} data-testid="uil-search-wrap">
      <div className="uil-search-field" data-open={open ? "true" : undefined}>
        <Icon name="search" size={13} stroke={1.9} className="uil-search-icon" />
        <input
          ref={inputRef}
          type="text"
          role="combobox"
          aria-expanded={open}
          aria-controls="uil-search-listbox"
          aria-autocomplete="list"
          aria-label={t("settings-ui-layout.search_aria")}
          data-testid="uil-search-input"
          className="uil-search-input"
          placeholder={t("settings-ui-layout.search_placeholder")}
          value={query}
          onFocus={() => setOpen(true)}
          onChange={(e) => {
            setQuery(e.target.value);
            if (!open) setOpen(true);
          }}
          onKeyDown={handleInputKeyDown}
        />
        {query ? (
          <button
            type="button"
            className="uil-search-clear"
            data-testid="uil-search-clear"
            aria-label={t("settings-ui-layout.search_clear")}
            onClick={() => {
              setQuery("");
              inputRef.current?.focus();
            }}
          >
            <Icon name="x" size={11} stroke={2.1} />
          </button>
        ) : (
          <>
            <button
              type="button"
              className="uil-search-dir-btn"
              data-testid="uil-locate-trigger"
              data-active={open && showingRegionsDirectory ? "true" : undefined}
              aria-expanded={open && showingRegionsDirectory}
              aria-haspopup="listbox"
              aria-label={t("settings-ui-layout.search_browse_regions_aria", {
                region: t(activeRegion.titleKey),
                count: visibleRegions.length,
              })}
              title={t("settings-ui-layout.search_browse_regions_hint", {
                region: t(activeRegion.titleKey),
                count: visibleRegions.length,
              })}
              onClick={() => {
                if (open && showingRegionsDirectory) {
                  setOpen(false);
                } else {
                  setBrowseTab("regions");
                  setOpen(true);
                }
              }}
            >
              <Icon name="list" size={12} stroke={1.9} />
            </button>
            <kbd className="uil-search-kbd" aria-hidden="true">/</kbd>
          </>
        )}
      </div>

      {open && (
        <div
          id="uil-search-listbox"
          className="uil-locate-menu uil-search-menu"
          role="listbox"
          data-testid="uil-search-results"
          aria-label={t("settings-ui-layout.search_results_aria")}
        >
          <div className="uil-search-menu-head">
            <div className="uil-filter-tabs" role="group" aria-label={t("settings-ui-layout.search_filter_aria")}>
              <button
                type="button"
                className="uil-filter-tab"
                data-testid="uil-search-filter-all"
                aria-pressed={browseTab === "all"}
                onClick={() => setBrowseTab("all")}
              >
                {t("settings-ui-layout.filter_all")}
              </button>
              {!query.trim() && (
                <button
                  type="button"
                  className="uil-filter-tab"
                  data-testid="uil-search-filter-regions"
                  aria-pressed={browseTab === "regions"}
                  onClick={() => setBrowseTab("regions")}
                >
                  {t("settings-ui-layout.search_filter_regions", { count: visibleRegions.length })}
                </button>
              )}
              <button
                type="button"
                className="uil-filter-tab"
                data-testid="uil-search-filter-hidden"
                aria-pressed={browseTab === "hidden"}
                onClick={() => setBrowseTab("hidden")}
              >
                {t("settings-ui-layout.filter_hidden", { count: hiddenEntriesCount })}
              </button>
            </div>
            <span className="uil-search-scope-note">{t("settings-ui-layout.search_keeps_scope_hint")}</span>
          </div>

          {showingRegionsDirectory ? (
            <div className="uil-search-regions-list" data-testid="uil-regions-directory">
              {WORKBENCH_DOMAINS.map((domain) => {
                const domainRegions = visibleRegions.filter(({ region }) => region.domain === domain.id);
                if (!domainRegions.length) return null;
                return (
                  <div key={domain.id} className="uil-locate-group">
                    <div className="uil-locate-group-label">{t(domain.titleKey)}</div>
                    {domainRegions.map(({ region }) => {
                      const isCurrent = region.id === activeRegion.id;
                      return (
                        <button
                          key={region.id}
                          type="button"
                          role="option"
                          aria-selected={isCurrent}
                          data-active={isCurrent ? "true" : undefined}
                          data-locate-slot={region.id}
                          className="uil-locate-item"
                          onClick={() => {
                            setOpen(false);
                            focusRegion(region.id, { scrollFeed: true });
                          }}
                        >
                          <Icon name={region.icon} size={13} stroke={1.8} className="uil-menu-item-icon" />
                          <span className="uil-locate-item-label">{t(region.titleKey)}</span>
                          {isCurrent && <Icon name="check" size={12} stroke={2.2} />}
                        </button>
                      );
                    })}
                  </div>
                );
              })}
            </div>
          ) : results.length === 0 ? (
            <p className="uil-pop-empty" data-testid="uil-search-empty">
              {t("settings-ui-layout.search_empty")}
            </p>
          ) : (
            <div className="uil-search-list">
              {results.map((entry, idx) => {
                const badge = statusBadgeOf(entry.status);
                const isActive = idx === activeIndex;
                const platformSummary = entry.supportedOnPreviewHost
                  ? formatClients(entry.supportedHosts)
                  : t("settings-ui-layout.search_unsupported_on_host", {
                      host: t(`settings-ui-layout.platform_${previewHost}`),
                    });

                return (
                  <button
                    key={entry.key}
                    type="button"
                    role="option"
                    aria-selected={isActive}
                    data-active={isActive ? "true" : undefined}
                    data-search-result={entry.itemId ?? entry.regionId}
                    data-search-kind={entry.kind}
                    data-search-status={entry.status}
                    data-platform-supported={entry.supportedOnPreviewHost ? "true" : "false"}
                    className="uil-search-item"
                    onMouseEnter={() => setActiveIndex(idx)}
                    onClick={() => handlePick(entry)}
                  >
                    <span className="uil-search-item-icon">
                      <Icon name={entry.icon} size={13} stroke={1.85} />
                    </span>
                    <span className="uil-search-item-copy">
                      <span className="uil-search-item-top">
                        <span className="uil-search-item-title">{entry.title}</span>
                        {badge && (
                          <span className="uil-search-pill" data-tone={badge.tone}>
                            {badge.label}
                          </span>
                        )}
                      </span>
                      <span className="uil-search-item-meta">
                        <span className="uil-search-item-sub">{entry.subtitle}</span>
                        <span
                          className="uil-search-platform"
                          data-unsupported={!entry.supportedOnPreviewHost ? "true" : undefined}
                        >
                          {platformSummary}
                        </span>
                      </span>
                    </span>
                  </button>
                );
              })}
            </div>
          )}
        </div>
      )}
    </div>
  );
}
