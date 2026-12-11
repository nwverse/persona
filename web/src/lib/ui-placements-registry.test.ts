import { existsSync, readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { composerActionsPlacementBinding } from "../views/chat/composer-actions-placements";
import { conversationHeaderPlacementBinding } from "../views/chat/conversation-header-placements";
import { messageFooterPlacementBinding } from "../views/chat/message-footer-placements";
import { selectionToolbarPlacementBinding } from "../views/chat/selection-toolbar-placements";
import { WEB_UI_PLACEMENT_REGISTRY, type WebUIPlacementRegion } from "./ui-placements-registry";

const repoFile = (name: string) => new URL(`../../../${name}`, import.meta.url);
const readJSON = (name: string) => JSON.parse(readFileSync(repoFile(name), "utf8"));
const inventory: Record<string, { status: "pending" | "migrated"; hosts: { web?: string[] } }> =
  readJSON("scripts/ci/ui_placement_regions.json");
const webAreas = Object.entries(inventory).filter(([, area]) => area.hosts.web?.length);
const regions: WebUIPlacementRegion[] = Object.values(WEB_UI_PLACEMENT_REGISTRY).flat();
const schema = readJSON("schema/wire/ui-placements.schema.json").$defs;
const regionIDPattern = new RegExp(schema.UIPlacementRegionID.pattern);
const entryIDPattern = new RegExp(schema.UIPlacementID.pattern);
const entryID = (entry: string | { id: string }) => typeof entry === "string" ? entry : entry.id;

// Keep the composition root tied to the declarations the hosts actually consume.
const boundHosts = {
  "web/src/views/chat/ChatHeaderActions.tsx": conversationHeaderPlacementBinding,
  "web/src/views/chat/MessageActions.tsx": messageFooterPlacementBinding,
  "web/src/views/chat/ReplyBar.tsx": messageFooterPlacementBinding,
  "web/src/views/chat/CommentBar.tsx": selectionToolbarPlacementBinding,
  "web/src/views/chat/Composer.tsx": composerActionsPlacementBinding,
  "web/src/views/chat/ComposerPanel.tsx": composerActionsPlacementBinding,
  "web/src/views/chat/ContextMeter.tsx": composerActionsPlacementBinding,
};

describe("Web placement composition root", () => {
  it("accounts for each and only each audited Web area and resolves all of its source hosts", () => {
    expect(Object.keys(WEB_UI_PLACEMENT_REGISTRY).sort()).toEqual(webAreas.map(([key]) => key).sort());
    const sourceHosts = new Set(webAreas.flatMap(([, area]) => area.hosts.web!));
    for (const path of sourceHosts) expect(existsSync(repoFile(path)), path).toBe(true);
  });

  it("issues unique region and entry IDs in the wire namespaces", () => {
    const ids = new Set<string>();
    const verify = (id: string, pattern: RegExp) => {
      expect(id).toMatch(pattern);
      expect(id).toMatch(/^(core\/[^/]+|module\/[^/]+\/[^/]+)$/);
      expect(ids.has(id), `Duplicate placement ID ${id}`).toBe(false);
      ids.add(id);
    };
    for (const region of regions) {
      verify(region.id, regionIDPattern);
      if ("entries" in region) region.entries.forEach((entry) => verify(entryID(entry), entryIDPattern));
    }
  });

  it("reconciles ratcheted hosts and each bound entry in both directions", () => {
    const allRegisteredEntryIds = new Set(
      regions.flatMap((region) => ("entries" in region ? region.entries.map(entryID) : [])),
    );
    const migrated = new Map<string, { region: string; entries: string[]; fullyRatcheted: boolean }>();
    for (const [area, containers] of Object.entries(WEB_UI_PLACEMENT_REGISTRY)) {
      const audit = inventory[area];
      const declaredHosts: string[] = [];
      for (const region of containers) {
        if (!("migratedHosts" in region)) continue;
        for (const path of region.migratedHosts) {
          expect(migrated.has(path), `Duplicate consumer ${path}`).toBe(false);
          migrated.set(path, {
            region: region.id,
            entries: region.entries.map(entryID),
            fullyRatcheted: audit.status === "migrated",
          });
          declaredHosts.push(path);
        }
      }
      if (audit.status === "migrated") {
        expect(declaredHosts.sort(), area).toEqual([...audit.hosts.web!].sort());
      } else {
        for (const path of declaredHosts) {
          expect(audit.hosts.web, `${area}: ${path}`).toContain(path);
        }
      }
    }
    expect([...migrated.keys()].sort()).toEqual(Object.keys(boundHosts).sort());
    for (const [path, binding] of Object.entries(boundHosts)) {
      const declaration = migrated.get(path);
      expect(declaration?.region, path).toBe(binding.region);
      if (declaration?.fullyRatcheted) {
        expect(declaration.entries.sort(), path).toEqual(Object.keys(binding.entries).sort());
      } else {
        for (const id of Object.keys(binding.entries)) {
          expect(allRegisteredEntryIds.has(id), `${path}: unregistered entry ${id}`).toBe(true);
        }
      }
    }
  });

  it("keeps existing navigation attributes under the navigation owner", () => {
    const legacy = regions.flatMap((region) => "owner" in region && region.owner === "navigation"
      ? [[region.kind, region.field]]
      : []);
    expect(legacy.sort()).toEqual([
      ["grouped_nav", "pages"], ["ordered_items", "overview"],
    ]);
  });
});
