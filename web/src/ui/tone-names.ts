// Shared tone identifiers, kept free of React/DOM side effects so ui/look.ts (first screen) does not pull
// Settings-only tone writers or listeners into the startup bundle.
export const TONES = ["default", "graphite", "dimmed", "warm", "midnight", "oled", "forest", "lavender", "paper"] as const;
export type Tone = (typeof TONES)[number];
