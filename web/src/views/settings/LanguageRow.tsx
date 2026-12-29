// Settings › General › Appearance › Language (docs/protocol/i18n.md): Match system, or one of the three languages, each by its own name.
import { useState } from "react";
import { LANG_NAMES, LANGS, languagePreference, setLanguagePreference, systemLanguage, t, type LangPreference } from "../../i18n";
import { SettingsSelect, type SettingsSelectOption } from "./SettingsSelect";
import { Row } from "./SettingsParts";

// Let the system choose a local font for names written in non-Latin scripts.
const nonLatin = /[^\p{Script=Latin}\p{Script=Common}\p{Script=Inherited}]/u;

/** Every configured language as a SettingsSelect option, each named and tagged by its own language. */
export function languageOptions(): SettingsSelectOption[] {
  return LANGS.map((l) => ({
    value: l,
    label: LANG_NAMES[l],
    lang: l,
    labelClassName: nonLatin.test(LANG_NAMES[l]) ? "font-system" : undefined,
  }));
}

export function LanguageRow() {
  const [pref, setPref] = useState<LangPreference>(languagePreference);
  const choose = (p: LangPreference) => {
    setPref(p);
    setLanguagePreference(p);
  };
  const options: SettingsSelectOption[] = [
    { value: "system", label: t("language.system_detail", { language: LANG_NAMES[systemLanguage()] }) },
    ...languageOptions(),
  ];
  return (
    <Row label={t("language.label")} hint={t("language.hint")} wrapHint stackOnNarrow anchor="language">
      {/* on a phone under its sentence, the width of the row */}
      <SettingsSelect
        value={pref}
        options={options}
        onChange={(value) => choose(value as LangPreference)}
        ariaLabel={t("language.label")}
        className="min-w-[140px] max-sm:w-full"
      />
    </Row>
  );
}
