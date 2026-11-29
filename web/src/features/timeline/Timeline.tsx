import { useLayoutEffect, useRef } from "react";

import { useAppState, useMessageActions } from "../../app/AppProvider";

const timeLabel = new Intl.DateTimeFormat("ru", { hour: "2-digit", minute: "2-digit" });

export function Timeline({ chatId }: { chatId: string }) {
  const { history, profile } = useAppState();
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
                <li key={item.id} data-message-id={item.id} className={item.authorId === profile?.id ? "own-message" : undefined}>
                  <div className="message-meta">
                    <strong>{item.authorId === profile?.id ? "Вы" : item.authorName}</strong>
                    <time dateTime={new Date(item.createdAt).toISOString()}>{timeLabel.format(item.createdAt)}</time>
                  </div>
                  <p>{item.text}</p>
                </li>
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
