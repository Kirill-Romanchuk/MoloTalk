import type { VisiblePresence } from "../../state/store";

export function PresenceLabel({ status }: { status?: VisiblePresence }) {
  if (!status) return null;
  return <span className={`presence-label presence-label-${status}`}>
    {status === "online" ? "В сети" : "Не в сети"}
  </span>;
}
