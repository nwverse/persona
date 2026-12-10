import { IconButton } from "../../ui/atoms";

export function ChatHeaderActions({ label, open, onSelect }: {
  label: string;
  open: boolean;
  onSelect: () => void;
}) {
  return <IconButton icon="todo" label={label} pressed={open} onClick={onSelect} />;
}
