import { extensionThemeTokens, scopedThemeCSS, themeKey, type ExtensionTheme } from "./extension-theme";
import { setExtensionThemeActive } from "./look";
import { tone } from "./tone";

/** Applies the selected extension theme and returns its cleanup. Loaded only for a selected theme. */
export function applyExtensionTheme(current: ExtensionTheme): () => void {
  const root = document.documentElement;
  const tokens = { light: extensionThemeTokens(current, "light"), dark: extensionThemeTokens(current, "dark") };
  const keys = new Set([...Object.keys(tokens.light), ...Object.keys(tokens.dark)]);
  const before = [...keys].map((key) => ({ key, value: root.style.getPropertyValue(key), priority: root.style.getPropertyPriority(key) }));
  const restore = () => before.forEach(({ key, value, priority }) => value ? root.style.setProperty(key, value, priority) : root.style.removeProperty(key));
  const apply = () => {
    restore();
    const scheme = root.classList.contains("dark") ? "dark" : "light";
    const page = extensionThemeTokens(current, scheme, tone(scheme));
    Object.entries(page).forEach(([key, value]) => root.style.setProperty(key, value));
    root.dataset.extensionTheme = themeKey(current);
  };
  apply();
  // Terminals can read the theme's colors for a different scheme than the page's.
  const scoped = document.createElement("style");
  scoped.textContent = scopedThemeCSS(tokens);
  document.head.appendChild(scoped);
  setExtensionThemeActive(true);
  const observer = new MutationObserver(apply);
  observer.observe(root, { attributes: true, attributeFilter: ["class", "data-light-theme", "data-dark-theme"] });
  return () => {
    observer.disconnect();
    restore();
    scoped.remove();
    delete root.dataset.extensionTheme;
    setExtensionThemeActive(false);
  };
}
