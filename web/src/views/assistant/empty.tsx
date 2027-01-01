// The empty page or section. In a file of its own because the first screen draws it, and nothing else of parts.tsx.
import { Icon, type IconName } from "../../ui/icons";

/** An empty page or section: an icon, a line, what to do. */
export function Empty({ icon, title, children, action }: { icon: IconName; title: string; children?: React.ReactNode; action?: React.ReactNode }) {
  return (
    <div className="flex flex-col items-center px-6 py-14 text-center">
      <span className="mb-3 flex size-11 items-center justify-center rounded-full bg-field text-ink-3">
        <Icon name={icon} size={19} />
      </span>
      <p className="text-[13.5px] font-medium text-ink">{title}</p>
      {children && <p className="mt-1 max-w-sm text-[12.5px] leading-relaxed text-ink-3">{children}</p>}
      {action && <div className="mt-4">{action}</div>}
    </div>
  );
}
