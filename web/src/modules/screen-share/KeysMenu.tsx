// The live screen's Keys menu (#34991, ./keys): full screen that hands the page the browser's own shortcuts where the
// browser can (Keyboard Lock), and the same shortcuts sent from the menu where it can't, or without going full screen.
import { useState } from "react";
import { cx, Menu, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { t } from "../../i18n";
import type { MenuItem } from "../../ui/menu-model";
import { CHORDS, canFullscreen, canLockKeyboard, chordLabel, keyboardFullscreen, type Chord } from "./keys";

export default function KeysMenu({ name, mac, fullscreenOf, onChord, onDone }: {
  name: string;
  /** The remote is a Mac (Cmd), else a Linux desktop (Ctrl). */
  mac: boolean;
  /** What goes full screen: the whole page, so its bar stays. */
  fullscreenOf: () => Element | null;
  onChord: (c: Chord) => void;
  /** After a choice: the screen takes the keys again. */
  onDone?: () => void;
}) {
  const [at, setAt] = useState<HTMLElement | null>(null);
  const el = fullscreenOf();
  const lock = canLockKeyboard();
  const items: MenuItem[] = [
    ...(canFullscreen(el)
      ? [{
          key: "fullscreen",
          icon: "maximize-2",
          label: lock ? t("screen-share-screenview.keys_fullscreen") : t("screen-share-screenview.keys_fullscreen_plain"),
          detail: lock ? t("screen-share-screenview.keys_fullscreen_detail", { name }) : t("screen-share-screenview.keys_fullscreen_plain_detail"),
          onSelect: () => {
            const target = fullscreenOf();
            if (!target) return;
            void keyboardFullscreen(target).then((how) => {
              if (how === "failed") toast(t("screen-share-screenview.keys_fullscreen_failed"), "error");
              onDone?.();
            });
          },
        } as MenuItem]
      : []),
    { key: "send", label: t("screen-share-screenview.keys_menu"), heading: true, divider: canFullscreen(el), onSelect: () => {} } as MenuItem,
    ...CHORDS.map((c): MenuItem => ({
      key: `chord-${c.id}`,
      label: t(`screen-share-screenview.key_${c.id}`),
      hint: chordLabel(c, mac),
      onSelect: () => {
        onChord(c);
        onDone?.();
      },
    })),
  ];
  return (
    <>
      <button
        type="button"
        onClick={(e) => setAt(at ? null : e.currentTarget)}
        aria-haspopup="menu"
        aria-expanded={at !== null}
        title={t("screen-share-screenview.keys_menu")}
        data-testid="screen-keys"
        className={cx(
          "touch-hit flex h-7 shrink-0 items-center gap-1.5 whitespace-nowrap rounded-control px-2 text-label font-medium text-ink-2 transition-colors hover:bg-hover hover:text-ink",
          at && "bg-hover text-ink",
        )}
      >
        <Icon name="keyboard" size={14} />
        <span className="hidden sm:inline">{t("screen-share-screenview.keys")}</span>
      </button>
      {at && <Menu anchor={at} onClose={() => setAt(null)} align="right" width={240} items={items} />}
    </>
  );
}
