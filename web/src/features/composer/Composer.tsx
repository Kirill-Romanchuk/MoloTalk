import { useAppState, useMessageActions } from "../../app/AppProvider";
import { MESSAGE_FILE_ACCEPT } from "../../sync/avatarApi";
import { canSendDraft } from "../../sync/messageActions";

const fileErrors = {
  format: "Поддерживаемые форматы: JPG, JPEG, PNG, GIF, PDF и DOCX.",
  size: "Выберите непустой файл размером до 20 МиБ.",
  count: "К одному сообщению можно прикрепить до пяти файлов.",
};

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
      <label className="composer-files-label">
        Прикрепить файлы
        <input type="file" multiple accept={MESSAGE_FILE_ACCEPT} aria-label="Прикрепить файлы"
          disabled={sending || !available} onChange={(event) => {
            actions.addFiles(chatId, Array.from(event.target.files ?? []));
            event.target.value = "";
          }} />
      </label>
      {draft?.files?.length ? (
        <ul className="composer-files" aria-label="Файлы черновика">
          {draft.files.map((file) => (
            <li key={file.key}>
              <span>{file.name}</span>
              {file.status === "uploading" && <small role="status">Загрузка…</small>}
              {file.status === "failed" && <>
                <small role="status">Не загружен</small>
                <button type="button" onClick={() => void actions.retryFile(chatId, file.key)}
                  disabled={!available || sending}>Повторить загрузку</button>
              </>}
              <button type="button" aria-label={`Убрать ${file.name}`} disabled={sending || !available}
                onClick={() => actions.removeFile(chatId, file.key)}>Убрать</button>
            </li>
          ))}
        </ul>
      ) : null}
      {draft?.fileError && <p className="error" role="alert">{fileErrors[draft.fileError]}</p>}
      {tooLong && <p className="error" role="alert">Максимум 4096 символов.</p>}
      {failed && <p className="error" role="status">Не отправлено</p>}
      <button type="submit" disabled={!available || sending || !draft || !canSendDraft(draft)}>
        {sending ? "Отправляем…" : failed ? "Повторить отправку" : "Отправить"}
      </button>
    </form>
  );
}
