import { useAppState, useMessageActions } from "../../app/AppProvider";
import { validText } from "../../sync/messageActions";

export function Composer({ chatId }: { chatId: string }) {
  const { drafts, history } = useAppState();
  const actions = useMessageActions();
  const draft = drafts[chatId];
  const value = draft?.text ?? "";
  const sending = draft?.pending?.status === "sending";
  const failed = draft?.pending?.status === "failed";
  const tooLong = [...value].length > 4096;
  const available = history.chatId === chatId && history.status !== "unavailable";

  return (
    <form className="composer" aria-label="Редактор" onSubmit={(event) => {
      event.preventDefault();
      if (available) void actions.send(chatId);
    }}>
      <textarea
        aria-label="Текст сообщения"
        placeholder="Текст сообщения"
        value={value}
        onChange={(event) => actions.draft(chatId, event.target.value)}
        disabled={sending || !available}
        rows={3}
      />
      {tooLong && <p className="error" role="alert">Максимум 4096 символов.</p>}
      {failed && <p className="error" role="status">Не отправлено</p>}
      <button type="submit" disabled={!available || sending || !validText(value)}>
        {sending ? "Отправляем…" : failed ? "Повторить отправку" : "Отправить"}
      </button>
    </form>
  );
}
