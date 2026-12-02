import { useEffect, useId, useRef, useState, type FormEvent } from "react";

import { useAppActions, useAppState } from "../../app/AppProvider";
import { AvatarForm } from "./AvatarForm";
import { AuthError } from "../../sync/authError";
import { checkPassword, passwordMessages } from "../../sync/passwordPolicy";
import type { PasswordChange } from "../../sync/ports";

const invalidName = "Введите отображаемое имя от 1 до 64 символов, включая хотя бы один непробельный символ.";

function DisplayNameForm({ displayName }: { displayName: string }) {
  const { updateProfile } = useAppActions();
  const errorId = useId();
  const [draft, setDraft] = useState<string | null>(null);
  const [error, setError] = useState("");
  const [saved, setSaved] = useState(false);
  const [pending, setPending] = useState(false);
  const sending = useRef(false);
  const value = draft ?? displayName;

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (sending.current) return;
    setSaved(false);
    if (/^\p{White_Space}*$/u.test(value) || [...value].length > 64) {
      setError(invalidName);
      return;
    }
    sending.current = true;
    setPending(true);
    setError("");
    try {
      await updateProfile(value);
      setDraft(null);
      setSaved(true);
    } catch (failure) {
      setError(failure instanceof AuthError && failure.reason === "invalid_display_name"
        ? invalidName : "Не удалось сохранить имя. Попробуйте ещё раз.");
    } finally {
      sending.current = false;
      setPending(false);
    }
  }

  return (
    <form className="auth-form" aria-label="Изменение имени" aria-busy={pending} noValidate onSubmit={(event) => void submit(event)}>
      <label>
        Отображаемое имя
        <input
          name="displayName"
          autoComplete="nickname"
          required
          value={value}
          disabled={pending}
          aria-invalid={Boolean(error)}
          aria-describedby={error ? errorId : undefined}
          onChange={(event) => { setDraft(event.target.value); setError(""); setSaved(false); }}
        />
      </label>
      {error && <p className="error" role="alert" id={errorId}>{error}</p>}
      <button type="submit" disabled={pending}>Сохранить имя</button>
      {saved && <p role="status">Имя сохранено.</p>}
    </form>
  );
}

const passwordFields = [
  { field: "currentPassword", label: "Текущий пароль", autocomplete: "current-password" },
  { field: "newPassword", label: "Новый пароль", autocomplete: "new-password" },
  { field: "newPasswordConfirmation", label: "Повтор нового пароля", autocomplete: "new-password" },
] as const;

const emptyPasswords: PasswordChange = { currentPassword: "", newPassword: "", newPasswordConfirmation: "" };

interface PasswordError {
  field?: keyof PasswordChange;
  messages: string[];
}

function checkFields(input: PasswordChange): PasswordError | null {
  if (!input.currentPassword) return { field: "currentPassword", messages: ["Введите текущий пароль."] };
  const currentLength = [...input.currentPassword].length;
  if (currentLength < 6 || currentLength > 64) {
    return { field: "currentPassword", messages: ["Текущий пароль неверен."] };
  }
  if (input.newPassword !== input.newPasswordConfirmation) {
    return { field: "newPasswordConfirmation", messages: ["Новый пароль и подтверждение не совпадают."] };
  }
  if (input.newPassword === input.currentPassword) {
    return { field: "newPassword", messages: ["Новый пароль должен отличаться от текущего."] };
  }
  const rules = checkPassword(input.newPassword);
  return rules.length ? { field: "newPassword", messages: rules.map((rule) => passwordMessages[rule]) } : null;
}

function passwordError(failure: unknown): PasswordError {
  if (failure instanceof AuthError) {
    switch (failure.reason) {
      case "incorrect_current_password":
        return { field: "currentPassword", messages: ["Текущий пароль неверен."] };
      case "password_confirmation_mismatch":
        return { field: "newPasswordConfirmation", messages: ["Новый пароль и подтверждение не совпадают."] };
      case "same_password":
        return { field: "newPassword", messages: ["Новый пароль должен отличаться от текущего."] };
      case "invalid_password":
        return { field: "newPassword", messages: failure.rules.map((rule) => passwordMessages[rule]) };
    }
  }
  return { messages: ["Не удалось подтвердить смену пароля. Проверьте данные и повторите попытку."] };
}

function PasswordForm() {
  const { changePassword } = useAppActions();
  const errorId = useId();
  const [input, setInput] = useState(emptyPasswords);
  const [error, setError] = useState<PasswordError | null>(null);
  const [saved, setSaved] = useState(false);
  const [pending, setPending] = useState(false);
  const sending = useRef(false);

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (sending.current) return;
    setSaved(false);
    const invalid = checkFields(input);
    setError(invalid);
    if (invalid) return;
    sending.current = true;
    setPending(true);
    try {
      await changePassword(input);
      setSaved(true);
      setInput(emptyPasswords);
    } catch (failure) {
      setError(passwordError(failure));
    } finally {
      sending.current = false;
      setPending(false);
    }
  }

  return (
    <form className="auth-form" aria-label="Смена пароля" aria-busy={pending} noValidate onSubmit={(event) => void submit(event)}>
      {passwordFields.map(({ field, label, autocomplete }) => (
        <label key={field}>
          {label}
          <input
            type="password"
            name={field}
            autoComplete={autocomplete}
            required
            disabled={pending}
            value={input[field]}
            aria-invalid={error?.field === field}
            aria-describedby={error?.field === field ? errorId : undefined}
            onChange={(event) => {
              setInput({ ...input, [field]: event.target.value });
              setSaved(false);
              setError(null);
            }}
          />
        </label>
      ))}
      {error && (
        <div className="error" role="alert" id={errorId}>
          {error.messages.map((message) => <p key={message}>{message}</p>)}
        </div>
      )}
      <button type="submit" disabled={pending}>Сменить пароль</button>
      {saved && <p role="status">Пароль изменён.</p>}
    </form>
  );
}

export function ProfileScreen() {
  const { profile, error } = useAppState();
  const { loadProfile, observeProfile } = useAppActions();
  useEffect(() => observeProfile(), [observeProfile]);

  return (
    <section className="screen auth-screen" aria-label="Профиль">
      <h1>Профиль</h1>
      {profile && (
        <div key={profile.id}>
          <p>Вы вошли как <strong>{profile.displayName}</strong>{profile.username && ` (@${profile.username})`}</p>
          <AvatarForm id={profile.avatarAttachmentId} name={profile.displayName} />
          <h2>Имя</h2>
          <DisplayNameForm displayName={profile.displayName} />
          <h2>Пароль</h2>
          <PasswordForm />
        </div>
      )}
      {error === "profile_request_failed" && (
        <>
          <p className="error" role="alert">Не удалось загрузить профиль.</p>
          <button type="button" onClick={() => void loadProfile()}>Повторить загрузку</button>
        </>
      )}
    </section>
  );
}
