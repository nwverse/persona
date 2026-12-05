import type { ComponentProps } from "react";
import { Settings as LegacySettings } from "../SettingsLegacy";

// Keep existing destinations available during the foundation rollout (#23352).
export default function SettingsV2Entry(props: ComponentProps<typeof LegacySettings>) {
  return <LegacySettings {...props} />;
}
