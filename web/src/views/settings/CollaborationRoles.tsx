import { Suspense, useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { ApiError, credentialOwner, errorText, getToken, invalidateInFlightGets, subscribeCredentialOwner } from "../../lib/api";
import { lazyPage } from "../../lib/lazy-page";
import { providerName, type ModelProvider } from "../../lib/model-config";
import { resolvedModelDisplay, resolvedProviderDisplay } from "../../lib/model-config-execution";
import { deleteModelRole, MAX_MODEL_TIERS, modelRoles, saveModelRole, type ModelRole, type ModelRoles, type ModelRoleSaveInput } from "../../lib/model-profiles";
import { effortTitle } from "../../lib/session-actions";
import { Button, Dialog, Loading, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";

const RoleEditor = lazyPage(() => import("./CollaborationRoleEditor").then((module) => module.CollaborationRoleEditor));

type EditorSession = { id: string; role?: ModelRole; revision: number; handles: string[] };
type Props = { manager: string; providers: ModelProvider[]; refresh: number; onChanged: () => void };

export function CollaborationRoles(props: Props) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  return <RolesForOwner key={owner} owner={owner} {...props} />;
}

function RolesForOwner({ manager, owner, providers, refresh, onChanged }: Props & { owner: string }) {
  const [catalog, setCatalog] = useState<ModelRoles | null>();
  const [editor, setEditor] = useState<EditorSession>();
  const [readError, setReadError] = useState("");
  const [writeError, setWriteError] = useState("");
  const [busy, setBusy] = useState(false);
  const [retry, setRetry] = useState(0);
  const read = useRef<AbortController>(null);
  const writing = useRef(false);
  const alive = useRef(false);
  const token = useRef(getToken()).current;
  const current = () => alive.current && credentialOwner() === owner;

  useLayoutEffect(() => {
    alive.current = true;
    return () => { alive.current = false; read.current?.abort(); };
  }, []);

  useEffect(() => {
    read.current?.abort();
    const controller = new AbortController();
    read.current = controller;
    const isCurrent = () => !controller.signal.aborted && current();
    if (refresh || retry) invalidateInFlightGets("/model-roles");
    void modelRoles(manager, { token, tokenOwner: owner, isAuthContextCurrent: isCurrent, signal: controller.signal })
      .then((result) => {
        if (!isCurrent()) return;
        setCatalog(result);
        setReadError("");
      })
      .catch((error: unknown) => { if (isCurrent()) setReadError(errorText(error)); });
    return () => controller.abort();
  }, [manager, refresh, retry]);

  const open = (id: string, role?: ModelRole) => {
    if (!catalog || writing.current) return;
    setWriteError("");
    setEditor({ id, role, revision: catalog.revision, handles: Object.keys(catalog.roles) });
  };
  const close = () => { if (!writing.current) setEditor(undefined); };
  const write = async (change: (context: { token: string; tokenOwner: string; isAuthContextCurrent: () => boolean }) => Promise<ModelRoles>) => {
    if (writing.current || !current()) return;
    writing.current = true;
    setBusy(true);
    setWriteError("");
    try {
      const result = await change({ token, tokenOwner: owner, isAuthContextCurrent: current });
      if (!current()) return;
      read.current?.abort();
      setCatalog((previous) => (previous && previous.revision > result.revision ? previous : result));
      setReadError("");
      setEditor(undefined);
      toast(t("settings-collaborationroles.saved"), "ok");
      onChanged();
    } catch (error) {
      if (!current()) return;
      if (error instanceof ApiError && error.status === 409) {
        setWriteError(t("settings-collaborationroles.conflict"));
        setRetry((value) => value + 1);
      } else {
        setWriteError(errorText(error));
      }
    } finally {
      writing.current = false;
      if (current()) setBusy(false);
    }
  };

  if (catalog === null || (!catalog && !readError)) return null;
  const roles = Object.entries(catalog?.roles ?? {}).sort(([a, roleA], [b, roleB]) =>
    Number(Boolean(roleB.built_in)) - Number(Boolean(roleA.built_in)) || a.localeCompare(b));

  return (
    <section data-testid="collaboration-roles-card" aria-label={t("settings-collaborationroles.title")} className="mb-4 rounded-card bg-surface px-3.5 py-3 shadow-card">
      <div className="mb-2 flex flex-wrap items-center justify-between gap-2">
        <h3 className="text-label font-semibold text-ink">{t("settings-collaborationroles.title")}</h3>
        {catalog && <Button icon="plus" tone="quiet" size="sm" testId="add-collaboration-role" className="pointer-coarse:min-h-11" disabled={roles.length >= MAX_MODEL_TIERS} onClick={() => open("")}>{t("settings-collaborationroles.add")}</Button>}
      </div>
      {readError && (
        <div className="flex flex-wrap items-center justify-between gap-2">
          <p role="alert" className="text-submeta text-red">{readError}</p>
          <Button tone="quiet" onClick={() => setRetry((value) => value + 1)}>{t("settings-modelconfiguration.retry")}</Button>
        </div>
      )}
      <div className="divide-y divide-line">
        {roles.map(([id, role]) => {
          const resolved = role.effective_resolved;
          const launcher = resolvedProviderDisplay(resolved, providers) || (role.launcher && (providerName(`launcher.${role.launcher}`, providers) ?? role.launcher));
          const speed = role.speed && role.speed !== "standard" ? t(`settings-modelprofiles.tier_speed_${role.speed}`) : "";
          const detail = [launcher, resolvedModelDisplay(resolved) || role.model, effortTitle(resolved?.effort || role.effort || ""), speed, role.description].filter(Boolean).join(" · ");
          const distinct = role.display_name && role.display_name !== id;
          return <div key={id} className="py-0.5 first:pt-0 last:pb-0">
            <button type="button" data-testid={`collaboration-role-${id}`} onClick={() => open(id, role)}
              className="flex min-h-11 w-full min-w-0 items-center gap-2 rounded-control px-2 py-1 text-left transition-colors hover:bg-hover focus-visible:outline-accent">
              <span className="min-w-0 flex-1">
                <span className="flex min-w-0 items-center gap-1.5 text-label font-medium text-ink">
                  <span className="truncate text-accent-ink">@{role.display_name || id}</span>
                  {distinct && <span className="truncate text-submeta font-normal text-ink-3">@{id}</span>}
                  {role.built_in && <span className="shrink-0 rounded-control bg-inset px-1.5 text-submeta text-ink-2">{t("settings-collaborationroles.built_in")}</span>}
                </span>
                <span className="block truncate text-submeta text-ink-3" title={detail}>{detail || t("settings-modelconfiguration.not_configured")}</span>
              </span>
              <Icon name="chevronRight" size={13} className="shrink-0 text-ink-3" />
            </button>
          </div>;
        })}
      </div>
      {editor && (
        <Suspense fallback={<Dialog open onClose={close} title={t(editor.id ? "settings-collaborationroles.edit" : "settings-collaborationroles.add")}><Loading /></Dialog>}>
          <RoleEditor
            manager={manager} id={editor.id} role={editor.role} handles={editor.handles} providers={providers} busy={busy} error={writeError}
            onClose={close}
            onSave={(id: string, fields: Omit<ModelRoleSaveInput, "revision">) => void write((context) => saveModelRole(id, { ...fields, revision: editor.revision }, manager, context))}
            onDelete={editor.id && !editor.role?.built_in ? () => void write((context) => deleteModelRole(editor.id, editor.revision, manager, context)) : undefined}
          />
        </Suspense>
      )}
    </section>
  );
}
