import { useEffect, useLayoutEffect, useRef, useState } from "react";

import { useAppState, useMessageActions, useReceiptActions } from "../../app/AppProvider";
import type { ChatMessage, ReceiptSummary } from "../../state/store";
import { validEditText } from "../../sync/messageActions";
import { Avatar } from "../access/Avatar";
import { MessageFile } from "./MessageFile";

const timeLabel = new Intl.DateTimeFormat("ru", { hour: "2-digit", minute: "2-digit" });

interface EditDraft {
  text: string;
  revision: number;
  problem?: "conflict" | "failed";
}

function statusLabel(summary: ReceiptSummary | undefined) {
  if (summary?.recipients) {
    if (summary.read === summary.recipients) return "Прочитано";
    if (summary.delivered === summary.recipients) return "Доставлено";
  }
  return "Отправлено";
}

function MessageRow({ item, own, summary }: { item: ChatMessage; own: boolean; summary?: ReceiptSummary }) {
  const messages = useMessageActions();
  const [draft, setDraft] = useState<EditDraft>();
  const [pending, setPending] = useState(false);
  const [removeFailed, setRemoveFailed] = useState(false);
  const conflict = draft?.problem === "conflict";

  async function save() {
    if (!draft || pending || !validEditText(draft.text)) return;
    if (conflict && item.revision <= draft.revision) return;
    const revision = conflict ? item.revision : draft.revision;
    setPending(true);
    const result = await messages.edit(item.chatId, item.id, revision, draft.text);
    setDraft(result === "saved" ? undefined : { ...draft, revision, problem: result });
    setPending(false);
  }

  async function remove() {
    if (pending) return;
    setPending(true);
    setRemoveFailed(!await messages.remove(item.chatId, item.id));
    setPending(false);
  }

  return (
    <li data-message-id={item.id} className={own ? "own-message" : undefined}>
      <div className="message-meta">
        <Avatar id={item.authorAvatarId} name={item.authorName || "Автор"} />
        <strong>{own ? "Вы" : item.authorName}</strong>
        <time dateTime={new Date(item.createdAt).toISOString()}>{timeLabel.format(item.createdAt)}</time>
        {item.editedAt !== undefined && <small>изменено</small>}
        {own && <small className="receipt-status" role="status">{statusLabel(summary)}</small>}
      </div>
      {item.text && <p>{item.text}</p>}
      {item.attachments?.length ? (
        <ul className="message-files" aria-label="Вложения сообщения">
          {item.attachments.map((file) => (
            <MessageFile key={file.id} chatId={item.chatId} messageId={item.id} file={file}
              linked={item.attachmentsLinked === true} />
          ))}
        </ul>
      ) : null}
      {own && (draft ? (
        <form className="message-editor" aria-label="Правка сообщения" onSubmit={(event) => {
          event.preventDefault();
          void save();
        }}>
          <textarea aria-label="Текст правки" value={draft.text} disabled={pending}
            onChange={(event) => setDraft({ ...draft, text: event.target.value })} />
          {conflict && <p role="alert">Сообщение уже изменилось. Текущая версия показана над полем правки.</p>}
          {draft.problem === "failed" && <p role="alert">Правку не удалось сохранить.</p>}
          {!validEditText(draft.text) && <p role="status">Текст должен содержать до 4096 символов без нулевого символа.</p>}
          <div className="message-actions">
            <button type="submit" disabled={pending || !validEditText(draft.text) || (conflict && item.revision <= draft.revision)}>
              {conflict ? "Повторить с новой версией" : "Сохранить"}
            </button>
            <button type="button" disabled={pending} onClick={() => setDraft(undefined)}>Отмена</button>
          </div>
        </form>
      ) : (
        <div className="message-actions">
          <button type="button" disabled={pending} onClick={() => {
            setRemoveFailed(false);
            setDraft({ text: item.text ?? "", revision: item.revision });
          }}>Редактировать</button>
          <button type="button" disabled={pending} onClick={() => void remove()}>Удалить</button>
        </div>
      ))}
      {removeFailed && <p role="alert">Сообщение не удалось удалить.</p>}
    </li>
  );
}

export function Timeline({ chatId }: { chatId: string }) {
  const { history, profile, receiptSummaries } = useAppState();
  const receiptActions = useReceiptActions();
  const messages = useMessageActions();
  const scroller = useRef<HTMLDivElement>(null);
  const anchor = useRef<{ id: string; top: number } | null>(null);
  const followTail = useRef(true);
  const active = history.chatId === chatId;
  const visible = active ? history.items.filter((item) => !item.deleted) : [];

  useLayoutEffect(() => {
    const view = scroller.current;
    if (!view || history.paging) return;
    if (anchor.current) {
      const { id, top } = anchor.current;
      const row = view.querySelector(`[data-message-id="${id}"]`);
      if (row) view.scrollTop += row.getBoundingClientRect().top - top;
      anchor.current = null;
    } else if (followTail.current) {
      view.scrollTop = view.scrollHeight;
    }
  }, [history.items, history.paging]);

  useEffect(() => {
    const viewport = scroller.current;
    const actor = profile?.id;
    if (!active || !viewport || !actor || typeof IntersectionObserver === "undefined") return;
    const incoming = new Set(history.items.filter((item) => !item.deleted && item.authorId !== actor).map((item) => item.id));
    const inView = new Set<string>();
    const report = () => receiptActions.setVisible(chatId, document.hidden ? [] : [...inView]);
    const observer = new IntersectionObserver((entries) => {
      for (const entry of entries) {
        const id = (entry.target as HTMLElement).dataset.messageId;
        if (!id) continue;
        if (entry.isIntersecting && entry.intersectionRatio > 0) inView.add(id);
        else inView.delete(id);
      }
      report();
    }, { root: viewport });
    for (const row of viewport.querySelectorAll<HTMLElement>("[data-message-id]")) {
      if (row.dataset.messageId && incoming.has(row.dataset.messageId)) observer.observe(row);
    }
    document.addEventListener("visibilitychange", report);
    return () => {
      observer.disconnect();
      document.removeEventListener("visibilitychange", report);
      receiptActions.setVisible(chatId, []);
    };
  }, [active, chatId, history.items, profile?.id, receiptActions]);

  function loadEarlier() {
    const view = scroller.current;
    if (!view || !history.hasEarlier || history.paging) return;
    const top = view.getBoundingClientRect().top;
    const row = [...view.querySelectorAll<HTMLElement>("[data-message-id]")]
      .find((item) => item.getBoundingClientRect().bottom > top);
    if (row?.dataset.messageId) {
      anchor.current = { id: row.dataset.messageId, top: row.getBoundingClientRect().top };
    }
    followTail.current = false;
    void messages.loadEarlier();
  }

  return (
    <section className="timeline" aria-label="История и статусы">
      {active && history.status === "unavailable" ? (
        <p role="status">История недоступна.</p>
      ) : (
        <>
          {active && history.hasEarlier && (
            <button type="button" disabled={history.paging} onClick={loadEarlier}>Загрузить более ранние сообщения</button>
          )}
          <div className="message-scroll" ref={scroller} onScroll={(event) => {
            const view = event.currentTarget;
            followTail.current = view.scrollHeight - view.clientHeight - view.scrollTop < 48;
            if (view.scrollTop < 48 && !followTail.current) loadEarlier();
          }}>
            {!active || history.status === "loading" ? <p role="status">Загрузка истории…</p> : null}
            {active && history.status === "ready" && visible.length === 0 ? <p>В этом диалоге пока нет сообщений.</p> : null}
            <ol className="message-list">
              {visible.map((item) => (
                <MessageRow key={item.id} item={item} own={item.authorId === profile?.id}
                  summary={receiptSummaries[item.id]} />
              ))}
            </ol>
          </div>
          {active && history.status === "error" && (
            <div role="alert">
              Историю не удалось загрузить.{" "}
              <button type="button" onClick={() => void messages.refresh()}>Повторить</button>
            </div>
          )}
        </>
      )}
    </section>
  );
}
