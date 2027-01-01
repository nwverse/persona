// Vitest's globalSetup (vite.config.ts): the JSON files the tests' language catalogs are read from
// (i18n-catalogs.ts catalogJSONFile) are there before the first test starts. A CI shard begins with an empty cache, and
// Vitest's main process would otherwise write each file the first time a test asks for that catalog: creating a file
// can wait for tens of seconds on a busy CI host, and this write holds every worker meanwhile (#52631).
import { existsSync, readdirSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { catalogCacheDir, catalogKinds, catalogModule } from "../i18n-catalogs";

export default function writeTestCatalogs() {
  // A checkout that has run its tests has them; after an edit, a changed catalog is written when it is read.
  if (existsSync(catalogCacheDir) && readdirSync(catalogCacheDir).some((name) => name.endsWith(".json"))) return;
  const locales = fileURLToPath(new URL("../src/i18n/locales/", import.meta.url));
  for (const entry of readdirSync(locales, { withFileTypes: true })) {
    if (!entry.isDirectory()) continue;
    const meta = `${locales}${entry.name}/_meta.json`;
    for (const kind of catalogKinds(meta)) catalogModule(meta, kind, "file");
  }
}
