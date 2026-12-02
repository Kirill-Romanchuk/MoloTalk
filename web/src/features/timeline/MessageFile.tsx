import { useEffect, useRef, useState } from "react";

import { useMessageActions } from "../../app/AppProvider";
import type { MessageAttachment } from "../../state/store";

export function MessageFile({ chatId, messageId, file, linked }: {
  chatId: string; messageId: string; file: MessageAttachment; linked: boolean;
}) {
  const actions = useMessageActions();
  const [preview, setPreview] = useState<string>();
  const [loading, setLoading] = useState(false);
  const [failed, setFailed] = useState(false);
  const downloadRequest = useRef<AbortController | null>(null);

  useEffect(() => {
    if (!linked || !file.hasThumbnail) return;
    const request = new AbortController();
    let url: string | undefined;
    void actions.loadFile(chatId, messageId, file.id, true, request.signal).then((content) => {
      if (request.signal.aborted) return;
      url = URL.createObjectURL(content);
      setPreview(url);
    }).catch(() => undefined);
    return () => {
      request.abort();
      if (url) URL.revokeObjectURL(url);
    };
  }, [actions, chatId, file.id, file.hasThumbnail, linked, messageId]);

  useEffect(() => () => downloadRequest.current?.abort(), [chatId, messageId, file.id, linked]);

  async function download() {
    if (!linked || loading) return;
    const request = new AbortController();
    downloadRequest.current = request;
    setFailed(false);
    setLoading(true);
    try {
      const content = await actions.loadFile(chatId, messageId, file.id, false, request.signal);
      if (request.signal.aborted) return;
      const link = document.createElement("a");
      const url = URL.createObjectURL(content);
      link.href = url;
      link.download = file.filename;
      link.click();
      setTimeout(() => URL.revokeObjectURL(url), 1000);
    } catch {
      if (!request.signal.aborted) setFailed(true);
    } finally {
      if (!request.signal.aborted) setLoading(false);
    }
  }

  return (
    <li className="message-file">
      {linked && preview && <img src={preview} alt={file.filename} />}
      <span>{file.filename}</span>
      {linked ? (
        <button type="button" disabled={loading} onClick={() => void download()}
          aria-label={`Скачать ${file.filename}`}>{loading ? "Загрузка…" : "Скачать"}</button>
      ) : <small role="status">Ожидает привязки</small>}
      {failed && <small role="status">Файл недоступен. Попробуйте ещё раз.</small>}
    </li>
  );
}
