// Hub synchronization for `/api/v1/navigation` (start page, sidebar page arrangement, sidebar visibility, and
// Overview cards): loaded lazily on first hub `hello`, `navigation`, `features_changed`, default-manager change, or
// local sidebar/overview edit so cold first paint pays zero bytes for the reconciliation machinery.
import { api, ApiError } from "./api";
import { feedCacheScope } from "./feed-cache";
import { defaultManager, fromDefaultManager } from "./manager-choice";
import { adoptOverview, getOverviewPrefs, isSection, keepSections, noteOverviewKept, noteSectionsLocal, overviewChosen, overviewElsewhere, overviewKept, readOverview, sectionsLocal, type CardEntry, type SectionEntry } from "./overview-cards";
import { hasSidebarVisibility, hasSidebarVisibilityV2 } from "./sidebar-display";
import { adoptSidebarEnabled, adoptSidebarOmitted, adoptSidebarPrefs, chosen, getSidebarEnabled, getSidebarOmitted, getSidebarPrefs, readPrefs, type SidebarEdit } from "./sidebar-pages";
import { isResumed } from "./reconnect";
import {
  keepStartPage,
  noteStartPageSynced,
  startPage,
  startPageSynced,
  updateSidebarVisibilitySyncState,
} from "./start-page";

let omissionVersion = 0;
let enabledVersion = 0;

// Edits update this browser immediately; while a hello read is pending, replay their intent on its hub copy before
// sending the complete arrangement. PUTs go in order, and failed edits remain for the next hello.
let sending = false;
let unsent = false;
let readingSidebar: SidebarEdit[] | null = null;
let editsSidebar = 0;
let pushedSidebar = 0;
let pendingSidebar: SidebarEdit[] = [];
let heardSidebar: unknown[] = [];
let answeredSidebar: string[] = [];
let looseSidebar = false;
let scopeSidebar = feedCacheScope();
let ownerSidebar = 0;

function ownSidebar() {
  const scope = feedCacheScope();
  if (scope !== scopeSidebar) {
    scopeSidebar = scope;
    ownerSidebar++;
    sending = unsent = false;
    readingSidebar = null;
    editsSidebar = pushedSidebar = 0;
    pendingSidebar = [];
    heardSidebar = [];
    answeredSidebar = [];
    looseSidebar = false;
    noteStartPageSynced(null);
  }
  return ownerSidebar;
}

const mergeSidebar = (v: unknown) => pendingSidebar.reduce((p, edit) => edit(p), readPrefs(v));

function sendSidebar() {
  const owner = ownSidebar();
  if (startPageSynced() === false || sending || readingSidebar) return;
  sending = true;
  const count = pendingSidebar.length;
  const edits = ++editsSidebar;
  const hello = helloOverview;
  api<{ pages?: unknown }>("/navigation", { method: "PUT", json: { pages: getSidebarPrefs() } })
    .then(
      (r) => {
        if (owner !== ownSidebar()) return;
        noteStartPageSynced();
        pendingSidebar.splice(0, count);
        unsent = pendingSidebar.length > 0;
        if (r.pages && hello === helloOverview) answeredSidebar.push(sidebarKey(r.pages));
        else if (r.pages) looseSidebar = true;
        if (edits === editsSidebar && !readingSidebar && r.pages) adoptSidebarPrefs(r.pages);
      },
      (e) => {
        if (owner !== ownSidebar()) return;
        noteStartPageSynced(e);
        unsent = startPageSynced() !== false;
      },
    )
    .finally(() => {
      if (owner !== ownSidebar()) return;
      sending = false;
      settleSidebar();
      if (edits !== editsSidebar && unsent) sendSidebar();
    });
}

// Match answers against ordered pushes, as Overview does, including fields newer clients preserve.
const sidebarKey = (v: unknown) => JSON.stringify(readPrefs(v), (_key, value) =>
  value && typeof value === "object" && !Array.isArray(value) ? Object.fromEntries(Object.entries(value).sort(([a], [b]) => a.localeCompare(b))) : value);

function settleSidebar() {
  let next = 0;
  let last = -1;
  heardSidebar.forEach((p, i) => {
    if (next < answeredSidebar.length && sidebarKey(p) === answeredSidebar[next]) {
      next++;
      last = i;
    }
  });
  if (next < answeredSidebar.length) return;
  const latest = heardSidebar.at(-1);
  const take = last >= 0 || looseSidebar;
  heardSidebar = [];
  answeredSidebar = [];
  looseSidebar = false;
  if (take && latest) adoptSidebarPrefs(mergeSidebar(latest));
}

// Overview's cards and sections (lib/overview-cards.ts) go the same way, sent on their own.
const OLD_MANAGER = ["start is required", "start or pages is required"]; // #9328, #9351
const NO_SECTIONS = 'overview: "" / "" is not an extension\'s card';
let sendingOverview = false;
let againOverview = false;
let unsentOverview = false;
let editsOverview = 0;
let heardOverview: unknown[] = [];
let answeredOverview: string[] = [];
let helloOverview = 0;
let looseOverview = false;
let pushedOverview = 0;
const overviewVersion = () => pushedOverview + overviewElsewhere();
let scopeOverview = feedCacheScope();
let ownerOverview = 0;
let helloScope: string | null | undefined;

function syncFence() {
  updateSidebarVisibilitySyncState({
    helloScope,
    helloOverview,
    omissionVersion,
    enabledVersion,
  });
}

export function bumpOmissionVersion(): number {
  omissionVersion++;
  syncFence();
  return omissionVersion;
}

export function bumpEnabledVersion(): number {
  enabledVersion++;
  syncFence();
  return enabledVersion;
}

function retireOverview() {
  ownerOverview++;
  scopeOverview = feedCacheScope();
  sendingOverview = againOverview = unsentOverview = looseOverview = false;
  heardOverview = [];
  answeredOverview = [];
  noteOverviewKept(null);
}

function ownOverview() {
  if (feedCacheScope() !== scopeOverview) retireOverview();
  return ownerOverview;
}

const overviewKey = (v: unknown) =>
  JSON.stringify((Array.isArray(v) ? (v as Partial<CardEntry & SectionEntry>[]) : []).map((c) => [c?.extension, c?.id, c?.hidden ?? false, c?.span ?? "", c?.section]));

function sendOverview(probe = false, ask = false) {
  const owner = ownOverview();
  if (startPageSynced() === false || (overviewKept() === false && !probe)) return;
  if (sendingOverview) return void (againOverview = true);
  sendingOverview = true;
  editsOverview++;
  const hello = helloOverview;
  const cardsOnly = !probe && sectionsLocal();
  const list = getOverviewPrefs();
  api<{ overview?: unknown }>("/navigation", { method: "PUT", json: { overview: cardsOnly ? list.filter((e) => !isSection(e)) : list } })
    .then(
      (r) => ({ ok: true as const, r }),
      (e: unknown) => ({ ok: false as const, e }),
    )
    .then((done) => {
      if (owner !== ownOverview()) return;
      try {
        if (done.ok) {
          const r = done.r;
          noteStartPageSynced();
          unsentOverview = false;
          noteOverviewKept(Array.isArray(r.overview));
          if (!cardsOnly) noteSectionsLocal(false);
          if (Array.isArray(r.overview) && hello === helloOverview) answeredOverview.push(overviewKey(r.overview));
          else if (Array.isArray(r.overview)) looseOverview = true;
        } else {
          const e = done.e;
          noteStartPageSynced(e);
          const words = e instanceof ApiError && e.status === 400 ? String(e.body?.error) : "";
          const old = OLD_MANAGER.includes(words);
          const refused = words === NO_SECTIONS;
          if (old) noteOverviewKept(false);
          if (refused) {
            noteSectionsLocal(true);
            if (!ask) againOverview = true;
          }
          unsentOverview = !old && !refused && startPageSynced() !== false;
        }
      } finally {
        sendingOverview = false;
        if (againOverview) {
          againOverview = false;
          sendOverview();
        }
        if (!sendingOverview) settleOverview();
      }
    });
}

function settleOverview() {
  let last = -1;
  let next = 0;
  heardOverview.forEach((p, i) => {
    if (next < answeredOverview.length && overviewKey(p) === answeredOverview[next]) {
      next++;
      last = i;
    }
  });
  if (!unsentOverview && next < answeredOverview.length) return;
  const heard = heardOverview;
  const loose = looseOverview;
  heardOverview = [];
  answeredOverview = [];
  looseOverview = false;
  if (!unsentOverview && (last >= 0 || loose) && last < heard.length - 1) takeOverview(heard[heard.length - 1]);
}

function takeOverview(v: unknown) {
  const list = readOverview(v);
  if (list.some(isSection)) noteSectionsLocal(false);
  adoptOverview(sectionsLocal() ? keepSections(getOverviewPrefs(), list) : list);
}

function hubOverview(v: unknown[]) {
  noteOverviewKept(true);
  if (!sendingOverview && !answeredOverview.length && !unsentOverview) return takeOverview(v);
  heardOverview.push(v);
  if (!sendingOverview) settleOverview();
}

function sidebarVisibilityVersion(features: unknown) {
  if (!Array.isArray(features)) return 0;
  return hasSidebarVisibilityV2(features) ? 2 : hasSidebarVisibility(features) ? 1 : 0;
}

let visibility = 0;
let readFailed = false;
let featuresDuringRead = false;

function startNavigation() {
  ownOverview();
  helloOverview++;
  syncFence();
  heardOverview = [];
  answeredOverview = [];
  heardSidebar = [];
  answeredSidebar = [];
  looseSidebar = false;
  readNavigation();
}

function readNavigation() {
  const hello = helloOverview;
  const scope = feedCacheScope();
  const overtaken = () => hello !== helloOverview || scope !== feedCacheScope();
  const requested = visibility;
  featuresDuringRead = false;
  const start = startPage();
  const edits = sendingOverview ? -1 : editsOverview;
  const version = overviewVersion();
  const sidebarEdits = editsSidebar;
  const sidebarSending = sending;
  const sidebarVersion = pushedSidebar;
  const omissions = getSidebarOmitted();
  const enabledPages = getSidebarEnabled();
  readingSidebar = [...pendingSidebar];
  api<{ start?: string; pages?: unknown; sidebar_omitted?: unknown; sidebar_enabled?: unknown; overview?: unknown }>("/navigation", { dedupe: false }).then(
    (r) => {
      if (overtaken()) return;
      if (visibility > requested) return readNavigation();
      readFailed = false;
      noteStartPageSynced();
      if (omissions === getSidebarOmitted()) adoptSidebarOmitted(r.sidebar_omitted);
      if (enabledPages === getSidebarEnabled()) adoptSidebarEnabled(r.sidebar_enabled);
      const handover: Record<string, unknown> = {};
      const current = startPage();
      if (start === current) {
        if (typeof r.start === "string") keepStartPage(r.start);
        else if (current) handover.start = current;
      }
      const replay = readingSidebar ?? [];
      readingSidebar = null;
      const freshSidebar = sidebarVersion === pushedSidebar;
      if (r.pages && freshSidebar) {
        if (pendingSidebar.length && (!sidebarSending || sidebarEdits !== editsSidebar)) {
          adoptSidebarPrefs(replay.reduce((p, edit) => edit(p), readPrefs(r.pages)));
        } else if (!sidebarSending && !unsent && sidebarEdits === editsSidebar) adoptSidebarPrefs(r.pages);
      }
      if (unsent || (!r.pages && !sidebarSending && freshSidebar && sidebarEdits === editsSidebar && chosen(getSidebarPrefs()))) sendSidebar();
      if (Object.keys(handover).length) void api("/navigation", { method: "PUT", json: handover }).catch(() => {});
      const fresh = version === overviewVersion();
      if (Array.isArray(r.overview) && !unsentOverview && edits === editsOverview && fresh) {
        hubOverview(r.overview);
        if (sectionsLocal()) sendOverview(true, true);
      } else if (unsentOverview || overviewKept() === false || (fresh && overviewChosen())) sendOverview(true);
    },
    (e) => {
      if (overtaken()) return;
      if (featuresDuringRead) return readNavigation();
      readFailed = true;
      noteStartPageSynced(e);
      readingSidebar = null;
      if (unsent) sendSidebar();
    },
  );
}

export function handleSidebarPrefsSaved(edit: SidebarEdit) {
  ownSidebar();
  editsSidebar++;
  pendingSidebar.push(edit);
  readingSidebar?.push(edit);
  unsent = true;
  sendSidebar();
}

export function handleOverviewSaved() {
  editsOverview++;
  sendOverview();
}

export function handleHello(msg: Record<string, unknown>) {
  helloScope = feedCacheScope();
  syncFence();
  ownSidebar();
  getSidebarPrefs();
  visibility = sidebarVisibilityVersion(msg.features);
  if (isResumed(msg)) return;
  startNavigation();
}

export function handleDefaultManager(was: { id: string | null }) {
  if (was.id !== defaultManager() && helloScope === feedCacheScope()) startNavigation();
}

export function handleFeaturesChanged(msg: Record<string, unknown>) {
  if (helloScope !== feedCacheScope()) return;
  const before = visibility;
  visibility = sidebarVisibilityVersion(msg.features);
  if (readingSidebar) featuresDuringRead = true;
  else if (readFailed || visibility > before) readNavigation();
}

export function handleNavigationPush(msg: Record<string, unknown>) {
  if (helloScope !== feedCacheScope() || !fromDefaultManager(msg)) return;
  if (typeof msg.start === "string") keepStartPage(msg.start);
  ownSidebar();
  if (Array.isArray(msg.sidebar_omitted)) {
    omissionVersion++;
    syncFence();
    adoptSidebarOmitted(msg.sidebar_omitted);
  }
  if (Array.isArray(msg.sidebar_enabled)) {
    enabledVersion++;
    syncFence();
    adoptSidebarEnabled(msg.sidebar_enabled);
  }
  if (msg.pages) {
    pushedSidebar++;
    if (!sending && !answeredSidebar.length) adoptSidebarPrefs(mergeSidebar(msg.pages));
    else {
      heardSidebar.push(msg.pages);
      if (!sending) settleSidebar();
    }
  }
  if (Array.isArray(msg.overview)) {
    pushedOverview++;
    hubOverview(msg.overview);
  }
}
