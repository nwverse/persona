import { Suspense, useState } from "react";
import { t } from "../../i18n";
import { lazyPage } from "../../lib/lazy-page";
import type { TodoAsk } from "../../lib/todos";

const ImageViewer = lazyPage(() => import("../chat/ImageViewer").then((m) => m.ImageViewer));

/** Visual evidence shared by the Needs you tray and overview decision rows. */
export function DecisionVisualEvidence({ ask }: { ask: TodoAsk }) {
  const [open, setOpen] = useState<string>();
  const screenshots = (ask.visual_evidence?.screenshots ?? []).slice(0, 4);
  const images = screenshots.flatMap((shot, index) => {
    const url = shot.preview_url?.trim();
    if (!url) return [];
    const name = shot.label?.trim() || t("todos.image_label", { n: index + 1 });
    return [{ id: `decision-visual-${index}`, name, url, caption: shot.caption?.trim() }];
  });
  if (!screenshots.length) return null;
  const start = images.findIndex((image) => image.id === open);
  return (
    <section data-decision-visual-evidence aria-label={t("todos.images_section", { count: screenshots.length })} className="flex min-w-0 flex-col gap-1.5 pt-1">
      <span className="text-submeta font-medium text-ink-3">{t("todos.images_section", { count: screenshots.length })}</span>
      <div className="flex min-w-0 flex-wrap gap-2">
        {images.map((image) => (
          <button key={image.id} type="button" onClick={() => setOpen(image.id)} className="group flex w-40 min-w-0 flex-col gap-1 text-left" aria-label={t("todos.image_open", { name: image.name })}>
            <img src={image.url} alt={image.name} className="h-24 w-40 rounded-control object-cover ring-1 ring-inset ring-line transition-shadow group-hover:ring-2 group-hover:ring-accent" />
            <span className="truncate text-label font-medium text-ink-2">{image.name}</span>
            {image.caption && <span className="truncate text-submeta text-ink-3">{image.caption}</span>}
          </button>
        ))}
      </div>
      {screenshots.map((shot, index) => !shot.preview_url?.trim() && (
        <span key={`missing-${index}`} className="text-submeta text-ink-3">{shot.label?.trim() || t("todos.image_label", { n: index + 1 })}</span>
      ))}
      {start >= 0 && (
        <Suspense fallback={null}>
          <ImageViewer images={images.map((image) => ({ id: image.id, src: image.url, label: image.name, name: image.name }))} start={start} onClose={() => setOpen(undefined)} />
        </Suspense>
      )}
    </section>
  );
}
