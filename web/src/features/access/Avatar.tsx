import { useEffect, useState } from "react";
import { useAvatarActions } from "../../app/AppProvider";

export function Avatar({ id, name, large = false }: { id?: string; name: string; large?: boolean }) {
  const actions = useAvatarActions();
  const [preview, setPreview] = useState<{ id: string; url: string }>();
  const [failed, setFailed] = useState<string>();
  useEffect(() => id ? actions.watch(id, (url) => setPreview(url ? { id, url } : undefined)) : undefined, [actions, id]);
  const url = preview?.id === id && preview?.url !== failed ? preview?.url : undefined;
  const style = large ? "avatar avatar-large" : "avatar";
  return url ? (
    <img className={style} src={url} alt={large ? `Аватар ${name}` : ""} onError={() => setFailed(url)} />
  ) : (
    <span className={`${style} avatar-placeholder`} aria-hidden="true">{Array.from(name.trim())[0]?.toUpperCase() ?? "?"}</span>
  );
}
