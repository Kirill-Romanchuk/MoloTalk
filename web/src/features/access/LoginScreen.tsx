import { useRef, useState, type FormEvent } from "react";

import { useAppActions } from "../../app/AppProvider";
import { AuthError } from "../../sync/authError";
import {
  checkRegistrationPassword,
  passwordSpecialCharacters,
  type PasswordRule,
} from "../../sync/passwordPolicy";

const passwordMessages: Record<PasswordRule, string> = {
  F_Pwd_1: "Длина пароля должна быть от 6 до 64 символов.",
  F_Pwd_2: `Допустимы латинские буквы, цифры и символы ${passwordSpecialCharacters}`,
  F_Pwd_3: "Добавьте заглавную и строчную латинские буквы, цифру и специальный символ.",
};

type Mode = "login" | "register";

const usernameFormat = "От 3 до 32 символов. Начните с латинской буквы. Далее допустимы латинские буквы, цифры и подчёркивание.";
const emailFormat = "Введите корректный e-mail.";

interface FormError {
  field?: "identifier" | "email" | "password";
  messages: string[];
}

function formError(error: unknown, mode: Mode): FormError {
  if (error instanceof AuthError) {
    switch (error.reason) {
      case "username_taken":
        return { field: "identifier", messages: ["Этот username уже занят."] };
      case "email_taken":
        return { field: "email", messages: ["Этот e-mail уже занят."] };
      case "invalid_username":
        return { field: "identifier", messages: [usernameFormat] };
      case "invalid_email":
        return { field: "email", messages: [emailFormat] };
      case "invalid_password":
        return { field: "password", messages: error.rules.map((rule) => passwordMessages[rule]) };
      case "login_limited":
        return { messages: ["Слишком много попыток входа. Попробуйте позже."] };
      case "invalid_input":
      case "unauthenticated":
        return { messages: [mode === "login" ? "Неверный username, e-mail или пароль." : "Проверьте данные регистрации."] };
      case "session_unavailable":
        return { messages: ["Браузер не смог сохранить сеанс. Проверьте доступ к хранилищу и откройте защищённое подключение."] };
    }
  }
  return { messages: ["Сервис авторизации временно недоступен. Попробуйте ещё раз."] };
}

export function LoginScreen() {
  const actions = useAppActions();
  const [mode, setMode] = useState<Mode>("login");
  const [identifier, setIdentifier] = useState("");
  const [displayName, setDisplayName] = useState("");
  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const [error, setError] = useState<FormError | null>(null);
  const [submitting, setSubmitting] = useState(false);
  const inFlight = useRef(false);
  const registering = mode === "register";
  const filled = Boolean(identifier.trim() && password
    && (!registering || (displayName.trim() && email.trim())));
  const heading = registering ? "Регистрация" : "Вход";

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!filled || inFlight.current) {
      return;
    }
    if (registering) {
      if (!/^[A-Za-z][A-Za-z0-9_]{2,31}$/.test(identifier.trim())) {
        setError({ field: "identifier", messages: [usernameFormat] });
        return;
      }
      const address = email.trim();
      if (address.length > 254 || !/^[!-?A-~]+@[!-?A-~]+$/.test(address)) {
        setError({ field: "email", messages: [emailFormat] });
        return;
      }
      const rules = checkRegistrationPassword(password);
      if (rules.length > 0) {
        setError({ field: "password", messages: rules.map((rule) => passwordMessages[rule]) });
        return;
      }
    }

    inFlight.current = true;
    setSubmitting(true);
    setError(null);
    try {
      if (registering) {
        await actions.register({ identifier, password, displayName, email });
      } else {
        await actions.login({ identifier, password });
      }
      setPassword("");
      setEmail("");
    } catch (error) {
      setError(formError(error, mode));
    } finally {
      inFlight.current = false;
      setSubmitting(false);
    }
  }

  function switchMode() {
    setMode(registering ? "login" : "register");
    setDisplayName("");
    setIdentifier("");
    setEmail("");
    setPassword("");
    setError(null);
  }

  return (
    <section className="screen auth-screen" aria-labelledby="auth-heading">
      <h1 id="auth-heading">{heading}</h1>
      <form
        className="auth-form"
        aria-label={heading}
        aria-busy={submitting}
        noValidate
        onSubmit={(event) => void submit(event)}
      >
        {registering ? (
          <label>
            Отображаемое имя
            <input
              name="displayName"
              autoComplete="nickname"
              required
              disabled={submitting}
              value={displayName}
              onChange={(event) => { setDisplayName(event.target.value); setError(null); }}
            />
          </label>
        ) : null}
        <label>
          {registering ? "Username" : "Username или e-mail"}
          <input
            name="identifier"
            autoComplete="username"
            autoCapitalize="none"
            spellCheck={false}
            required
            disabled={submitting}
            value={identifier}
            aria-invalid={error?.field === "identifier"}
            aria-describedby={error?.field === "identifier" ? "auth-error" : registering ? "username-format" : undefined}
            onChange={(event) => { setIdentifier(event.target.value); setError(null); }}
          />
        </label>
        {registering && error?.field !== "identifier" ? (
          <small className="hint" id="username-format">{usernameFormat}</small>
        ) : null}
        {registering ? (
          <label>
            E-mail
            <input
              type="email"
              name="email"
              autoComplete="email"
              required
              disabled={submitting}
              value={email}
              aria-invalid={error?.field === "email"}
              aria-describedby={error?.field === "email" ? "auth-error" : undefined}
              onChange={(event) => { setEmail(event.target.value); setError(null); }}
            />
          </label>
        ) : null}
        <label>
          Пароль
          <input
            type="password"
            name="password"
            autoComplete={registering ? "new-password" : "current-password"}
            required
            disabled={submitting}
            value={password}
            aria-invalid={error?.field === "password"}
            aria-describedby={error?.field === "password" ? "auth-error" : undefined}
            onChange={(event) => { setPassword(event.target.value); setError(null); }}
          />
        </label>
        {error ? (
          <div id="auth-error" className="error" role="alert">
            {error.messages.map((message) => <p key={message}>{message}</p>)}
          </div>
        ) : null}
        <button type="submit" disabled={!filled || submitting}>
          {registering ? "Зарегистрироваться" : "Войти"}
        </button>
      </form>
      <button className="auth-mode" type="button" disabled={submitting} onClick={switchMode}>
        {registering ? "Ко входу" : "Создать аккаунт"}
      </button>
    </section>
  );
}
