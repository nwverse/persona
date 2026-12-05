// Static, fail-closed UI customization & Safe UI (?safe_ui=1) recovery section for Settings v2 Appearance (#23352).
// Uses only Persona design-system tokens (zero hex literals, zero arbitrary font sizes).
import { useEffect, useMemo, useState } from "react";
import { t } from "../../i18n";
import { isSafeUiMode } from "../../lib/settings/safe-ui";
import { createSurfaceHost, type SurfaceState } from "../../lib/settings/surface-host";
import { Button, Pill, toast } from "../../ui/atoms";
import { Group, Row, Switch } from "../settings/SettingsParts";

type PresetId = "default" | "compact" | "editorial" | "high-contrast";

interface TokenPreset {
  id: PresetId;
  nameKey: string;
  subKey: string;
  cardRadius: string;
  controlRadius: string;
  contrastNote: string;
  swatches: readonly [string, string, string];
}

const PRESET_KEY = "persona.uiPreset";
const SURFACE_ID = "settings.appearance.preview";
const SURFACE_CONTRACT_VERSION = 1;

const PRESETS: readonly TokenPreset[] = [
  {
    id: "default",
    nameKey: "settings-v2.preset_default",
    subKey: "settings-v2.preset_default_sub",
    cardRadius: "14px",
    controlRadius: "8px",
    contrastNote: "AA 4.9:1",
    swatches: ["sv2-swatch-canvas", "sv2-swatch-surface", "sv2-swatch-accent"],
  },
  {
    id: "compact",
    nameKey: "settings-v2.preset_compact",
    subKey: "settings-v2.preset_compact_sub",
    cardRadius: "8px",
    controlRadius: "6px",
    contrastNote: "AA 5.2:1",
    swatches: ["sv2-swatch-inset", "sv2-swatch-surface", "sv2-swatch-ink"],
  },
  {
    id: "editorial",
    nameKey: "settings-v2.preset_editorial",
    subKey: "settings-v2.preset_editorial_sub",
    cardRadius: "16px",
    controlRadius: "10px",
    contrastNote: "AA 5.1:1",
    swatches: ["sv2-swatch-page", "sv2-swatch-surface", "sv2-swatch-orange"],
  },
  {
    id: "high-contrast",
    nameKey: "settings-v2.preset_high_contrast",
    subKey: "settings-v2.preset_high_contrast_sub",
    cardRadius: "10px",
    controlRadius: "6px",
    contrastNote: "AAA 7.4:1",
    swatches: ["sv2-swatch-surface", "sv2-swatch-canvas", "sv2-swatch-accent"],
  },
];

function readPreset(): PresetId {
  try {
    const v = localStorage.getItem(PRESET_KEY) as PresetId | null;
    if (v && PRESETS.some((p) => p.id === v)) return v;
  } catch {
    // ignore storage failures
  }
  return "default";
}

function applyTokenPreset(id: PresetId, safeMode: boolean) {
  const root = document.documentElement;
  if (safeMode || id === "default") {
    root.style.removeProperty("--radius-card");
    root.style.removeProperty("--radius-control");
    root.removeAttribute("data-ui-preset");
    return;
  }
  const preset = PRESETS.find((p) => p.id === id);
  if (!preset) return;
  root.style.setProperty("--radius-card", preset.cardRadius);
  root.style.setProperty("--radius-control", preset.controlRadius);
  root.setAttribute("data-ui-preset", id);
}

export function AppearanceCustomizationSection() {
  const search = typeof location !== "undefined" ? location.search : "";
  const safeUi = isSafeUiMode(search);
  const [preset, setPreset] = useState<PresetId>(readPreset);

  const surfaceHost = useMemo(
    () =>
      createSurfaceHost<string>({
        id: SURFACE_ID,
        enabled: true,
        search,
        version: SURFACE_CONTRACT_VERSION,
        hostVersion: SURFACE_CONTRACT_VERSION,
      }),
    [search],
  );
  const [surfaceState, setSurfaceState] = useState<SurfaceState<string>>(() => surfaceHost.state);

  useEffect(() => {
    applyTokenPreset(preset, safeUi);
  }, [preset, safeUi]);

  useEffect(() => {
    let active = true;
    void surfaceHost.load(() => "ready").then((next) => {
      if (active) setSurfaceState(next);
    });
    return () => {
      active = false;
    };
  }, [surfaceHost]);

  const choosePreset = (id: PresetId) => {
    setPreset(id);
    try {
      if (id === "default") localStorage.removeItem(PRESET_KEY);
      else localStorage.setItem(PRESET_KEY, id);
    } catch {
      // ignore storage failures
    }
    applyTokenPreset(id, safeUi);
    const chosen = PRESETS.find((p) => p.id === id);
    if (chosen) {
      toast(t("settings-v2.preset_applied", { name: t(chosen.nameKey) }), "ok");
    }
  };

  const toggleSurface = (on: boolean) => {
    if (!on) {
      setSurfaceState(surfaceHost.disable());
      return;
    }
    surfaceHost.reset();
    void surfaceHost.load(() => "ready").then(setSurfaceState);
  };

  const toggleSafeUi = () => {
    const url = new URL(location.href);
    if (safeUi) url.searchParams.delete("safe_ui");
    else url.searchParams.set("safe_ui", "1");
    location.assign(url.toString());
  };

  const surfaceOn = !safeUi && surfaceState.kind === "custom";
  const surfaceFallback = surfaceState.kind === "builtin" && surfaceState.reason === "error";

  return (
    <>
      <Group anchor="ui-customization" title={t("settings-v2.presets_title")}>
        <div className="sv2-preset-grid" role="radiogroup" aria-label={t("settings-v2.presets_aria")}>
          {PRESETS.map((p) => {
            const active = !safeUi && preset === p.id;
            return (
              <button
                key={p.id}
                type="button"
                role="radio"
                aria-checked={active}
                disabled={safeUi}
                onClick={() => choosePreset(p.id)}
                data-ui-preset-option={p.id}
                className="sv2-preset-card"
              >
                <div className="flex w-full items-center justify-between gap-1">
                  <div className="flex items-center gap-1">
                    {p.swatches.map((cls, i) => (
                      <span key={i} className={`sv2-swatch ${cls}`} />
                    ))}
                  </div>
                  <span className="sv2-preset-contrast">{p.contrastNote}</span>
                </div>
                <div>
                  <div className="sv2-preset-title">{t(p.nameKey)}</div>
                  <div className="sv2-preset-sub">{t(p.subKey)}</div>
                </div>
              </button>
            );
          })}
        </div>
      </Group>

      <Group anchor="surface-host" title={t("settings-v2.surfaces_title")}>
        <Row
          label={t("settings-v2.surfaces_toggle")}
          hint={t("settings-v2.surfaces_hint")}
          wrapHint
        >
          <Switch
            on={surfaceOn}
            disabled={safeUi}
            onChange={toggleSurface}
            label={t("settings-v2.surfaces_toggle")}
          />
        </Row>
        {!safeUi && (surfaceOn || surfaceFallback) && (
          <div className="px-4 py-3">
            <div className="sv2-surface-box">
              <div className="min-w-0 flex-1">
                <div className="flex flex-wrap items-center gap-2 text-meta font-medium text-ink">
                  <span>
                    {surfaceFallback ? t("settings-v2.surface_fallback_title") : t("settings-v2.surface_healthy_title")}
                  </span>
                  <Pill tone={surfaceFallback ? "orange" : "green"}>
                    {surfaceFallback ? t("settings-v2.surface_fallback_pill") : t("settings-v2.surface_healthy_pill")}
                  </Pill>
                </div>
                <p className="mt-1 text-submeta text-ink-3">
                  {surfaceFallback ? t("settings-v2.surface_fallback_hint") : t("settings-v2.surface_healthy_hint")}
                </p>
              </div>
              <Button
                size="sm"
                tone="quiet"
                onClick={() => {
                  if (surfaceFallback) {
                    surfaceHost.reset();
                    void surfaceHost.load(() => "ready").then(setSurfaceState);
                  } else {
                    setSurfaceState(surfaceHost.reportRuntimeError());
                  }
                }}
              >
                {surfaceFallback ? t("settings-v2.surface_restore") : t("settings-v2.surface_test_fallback")}
              </Button>
            </div>
          </div>
        )}
      </Group>

      <Group anchor="safe-ui-escape" title={t("settings-v2.safe_ui_title")}>
        <Row
          label={t("settings-v2.safe_ui_row")}
          hint={t(safeUi ? "settings-v2.safe_ui_active_hint" : "settings-v2.safe_ui_idle_hint")}
          wrapHint
        >
          <Button tone={safeUi ? "primary" : "secondary"} size="sm" icon="shield" onClick={toggleSafeUi}>
            {t(safeUi ? "settings-v2.safe_ui_exit" : "settings-v2.safe_ui_enter")}
          </Button>
        </Row>
      </Group>
    </>
  );
}
