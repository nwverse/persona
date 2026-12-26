// Settings › Models › a provider › Engines (docs/integrations/launchers.md "Several harnesses on one gateway"): the other
// engines that use this provider's gateway. They share its address, key, headers, proxy and computers, so nothing is
// typed again; the hub first asks the gateway, without running a model, and says why when an engine can't run there.
import { useEffect, useState } from "react";
import { t } from "../../i18n";
import { api, errorText } from "../../lib/api";
import type { GatewayHarness } from "../../lib/launcher-gateways";
import { Button, Pill, toast } from "../../ui/atoms";
import { ProviderMark } from "../../ui/model-panel/ProviderMark";

const path = (name: string) => `/launchers/${encodeURIComponent(name)}/harnesses`;

export function LauncherHarnesses({ name, onChanged }: { name: string; onChanged: () => void }) {
  const [list, setList] = useState<GatewayHarness[]>([]);
  const [busy, setBusy] = useState("");
  const [problem, setProblem] = useState<{ runtime: string; text: string } | null>(null);
  useEffect(() => {
    let live = true;
    setList([]);
    setProblem(null);
    api<{ harnesses?: GatewayHarness[] }>(path(name))
      .then((r) => live && setList(r.harnesses ?? []))
      .catch(() => {}); // an older hub has no such setting: the provider runs its one engine, as before
    return () => { live = false; };
  }, [name]);
  if (list.length < 2) return null;

  const others = list.slice(1);
  const save = async (h: GatewayHarness, change: { on: boolean; model?: string; recheck?: boolean }) => {
    setBusy(h.runtime);
    setProblem(null);
    const kept = others.filter((x) => x.state === "ready" && x.runtime !== h.runtime);
    const harnesses = [...kept, ...(change.on ? [{ ...h, model: change.model ?? h.model }] : [])].map((x) => ({ runtime: x.runtime, ...(x.model ? { model: x.model } : {}) }));
    try {
      const r = await api<{ harnesses: GatewayHarness[] }>(path(name), { method: "PUT", timeout: 60_000, json: { harnesses, ...(change.recheck ? { recheck: true } : {}) } });
      setList(r.harnesses);
      toast(t("settings.harness_saved"), "ok");
      onChanged();
    } catch (e) {
      setProblem({ runtime: h.runtime, text: errorText(e) });
    } finally {
      setBusy("");
    }
  };

  return (
    <section data-launcher-harnesses aria-label={t("settings.harnesses_title")}>
      <h3 className="mb-1 text-label font-medium text-ink-2">{t("settings.harnesses_title")}</h3>
      <p className="mb-1.5 text-submeta leading-relaxed text-ink-3">{t("settings.harnesses_note")}</p>
      <div className="divide-y divide-line rounded-control border border-line">
        {list.map((h, i) => {
          const own = i === 0;
          const on = h.state === "ready";
          return (
            <div key={h.runtime} data-harness={h.runtime} className="flex flex-col gap-1.5 px-3 py-2">
              <div className="flex min-w-0 flex-wrap items-center gap-2">
                <ProviderMark engine={h.runtime} size={16} />
                <span className="min-w-0 flex-1 truncate text-meta text-ink">{h.name}</span>
                {own && <Pill>{t("settings.harness_own")}</Pill>}
                {!own && on && (
                  <Button size="sm" tone="quiet" disabled={Boolean(busy)} onClick={() => void save(h, { on: true, recheck: true })}>{t("settings.harness_recheck")}</Button>
                )}
                {!own && (
                  <Button size="sm" tone={on ? "quiet" : "secondary"} busy={busy === h.runtime} disabled={Boolean(busy)} testId={`harness-toggle-${h.runtime}`} onClick={() => void save(h, { on: !on })}>
                    {t(on ? "settings.harness_disable" : "settings.harness_enable")}
                  </Button>
                )}
              </div>
              {!own && on && (
                <label className="flex min-w-0 items-center gap-2 text-submeta text-ink-2">
                  <span className="shrink-0">{t("settings.harness_model")}</span>
                  <select value={h.model ?? ""} disabled={Boolean(busy)} data-testid={`harness-model-${h.runtime}`} onChange={(e) => void save(h, { on: true, model: e.target.value })}
                    className="min-w-0 rounded-control border border-line bg-surface px-2 py-1 text-submeta text-ink">
                    {(h.models ?? []).map((m) => <option key={m} value={m}>{m}</option>)}
                  </select>
                </label>
              )}
              {problem?.runtime === h.runtime && <p role="alert" className="text-submeta break-words text-red">{problem.text}</p>}
            </div>
          );
        })}
      </div>
    </section>
  );
}
