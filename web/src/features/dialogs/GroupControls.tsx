import { PresenceLabel } from "./PresenceLabel";
import { useEffect, useRef, useState, type FormEvent } from "react";
import { useNavigate } from "react-router-dom";
import { Code, ConnectError } from "@connectrpc/connect";

import { useAppState, useDialogActions } from "../../app/AppProvider";
import type { ChatSummary, GroupMember, Profile } from "../../state/store";
import { newClientId } from "../../sync/clientId";
import type { GroupCommand } from "../../sync/ports";
import { Avatar } from "../access/Avatar";

const memberLimit = 100;
const roleLabels = { owner: "Владелец", admin: "Администратор", member: "Участник" };

function failure(cause: unknown, invites: boolean) {
  switch (ConnectError.from(cause).code) {
    case Code.FailedPrecondition:
      return invites ? "В группе может быть не больше 100 участников." : "Группа недоступна для этого действия.";
    case Code.PermissionDenied:
      return "Ваша роль больше не позволяет выполнить это действие.";
    case Code.NotFound:
      return "Группа или пользователь недоступны.";
    case Code.Unauthenticated:
      return "Войдите снова, чтобы выполнить действие.";
    default:
      return "Не удалось выполнить действие. Попробуйте ещё раз.";
  }
}

function userLabel(user: Profile) {
  return user.username ? `${user.displayName} (@${user.username})` : user.displayName;
}

function GroupUserPicker({ excluded, disabled, choose }: {
  excluded: ReadonlySet<string>;
  disabled: boolean;
  choose(user: Profile): void;
}) {
  const dialogs = useDialogActions();
  const [query, setQuery] = useState("");
  const [result, setResult] = useState<{
    query: string; users: Profile[]; error: boolean;
  } | null>(null);
  const term = query.trim();
  const length = [...term].length;
  const searchable = length >= 2 && length <= 100;

  useEffect(() => {
    if (!searchable) return;
    let active = true;
    const timer = setTimeout(() => {
      void dialogs.findGroupUsers(term).then(
        (users) => { if (active) setResult({ query: term, users, error: false }); },
        () => { if (active) setResult({ query: term, users: [], error: true }); },
      );
    }, 150);
    return () => { active = false; clearTimeout(timer); };
  }, [dialogs, searchable, term]);

  const current = searchable && result?.query === term ? result : null;
  const users = current?.users.filter((user) => !excluded.has(user.id)) ?? [];
  return (
    <div className="dialog-search">
      <label>
        Найти участника
        <input type="search" value={query} maxLength={100} disabled={disabled}
          onChange={(event) => {
            const value = event.target.value;
            if (value.trim() !== term) setResult(null);
            setQuery(value);
          }} />
      </label>
      {searchable && !current && <p role="status">Поиск…</p>}
      {current?.error && <p role="alert">Не удалось найти участников. Измените запрос и попробуйте снова.</p>}
      {current && !current.error && users.length === 0 && <p>Подходящих пользователей нет.</p>}
      {users.length > 0 && <ul aria-label="Пользователи для группы">{users.map((user) => (
        <li key={user.id}>
          <button type="button" disabled={disabled} onClick={() => {
            choose(user);
            setQuery("");
            setResult(null);
          }}><Avatar id={user.avatarAttachmentId} name={user.displayName} />Добавить {userLabel(user)}</button>
        </li>
      ))}</ul>}
    </div>
  );
}

export function CreateGroup() {
  const profile = useAppState().profile;
  const dialogs = useDialogActions();
  const navigate = useNavigate();
  const [open, setOpen] = useState(false);
  const [name, setName] = useState("");
  const [members, setMembers] = useState<Profile[]>([]);
  const [error, setError] = useState("");
  const [pending, setPending] = useState(false);
  const attempt = useRef<{ signature: string; key: string } | null>(null);

  const excluded = new Set(members.map(({ id }) => id));
  if (profile) excluded.add(profile.id);
  const atLimit = members.length >= memberLimit - 1;
  const valid = name.trim().length > 0 && !name.includes("\0") && [...name].length <= 100;

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (!valid || pending) return;
    const ids = members.map(({ id }) => id).sort();
    const signature = JSON.stringify([name, ids]);
    if (attempt.current?.signature !== signature) attempt.current = { signature, key: newClientId() };
    setError("");
    setPending(true);
    try {
      const chatId = await dialogs.createGroup(name, ids, attempt.current.key);
      if (chatId) {
        close();
        navigate(`/chats/${chatId}`);
      }
    } catch (cause) {
      setError(failure(cause, true));
    } finally {
      setPending(false);
    }
  }

  function close() {
    setOpen(false);
    setName("");
    setMembers([]);
    setError("");
    attempt.current = null;
  }

  if (!open) return <button type="button" onClick={() => setOpen(true)}>Новая группа</button>;
  return (
    <form className="group-form" aria-label="Создание группы" onSubmit={(event) => void submit(event)}>
      <label>
        Название группы
        <input value={name} onChange={(event) => setName(event.target.value)} maxLength={200} disabled={pending} />
      </label>
      <GroupUserPicker excluded={excluded} disabled={pending || atLimit} choose={(user) => {
        setMembers((current) => [...current, user]);
      }} />
      {atLimit && <p role="status">В группе может быть не больше 100 участников.</p>}
      {members.length > 0 && <ul aria-label="Выбранные участники">{members.map((user) => (
        <li key={user.id}>
          {userLabel(user)}{" "}
          <button type="button" disabled={pending} onClick={() => setMembers((current) =>
            current.filter(({ id }) => id !== user.id))}>Убрать {user.displayName}</button>
        </li>
      ))}</ul>}
      {error && <p role="alert">{error}</p>}
      <div className="group-buttons">
        <button type="submit" disabled={!valid || pending}>Создать группу</button>
        <button type="button" disabled={pending} onClick={close}>Отмена</button>
      </div>
    </form>
  );
}

export function GroupMembers({ chat }: { chat: ChatSummary }) {
  const { profile, presence } = useAppState();
  const userId = profile?.id;
  const dialogs = useDialogActions();
  const navigate = useNavigate();
  const [pending, setPending] = useState(false);
  const [error, setError] = useState("");
  const members = chat.members ?? [];
  const actor = members.find(({ id }) => id === userId);
  const owner = actor?.role === "owner";
  const canManage = owner || actor?.role === "admin";
  const excluded = new Set(members.map(({ id }) => id));
  const atLimit = members.length >= memberLimit;

  async function run(command: GroupCommand) {
    if (pending) return;
    setPending(true);
    setError("");
    try {
      const active = await dialogs.changeGroup(chat.id, command);
      if (active && command.kind === "leave") navigate("/chats", { replace: true });
    } catch (cause) {
      setError(failure(cause, command.kind === "add"));
    } finally {
      setPending(false);
    }
  }

  function controls(member: GroupMember) {
    if (member.id === userId || member.role === "owner") return null;
    return (
      <>
        {owner && <button type="button" disabled={pending} onClick={() => void run({
          kind: "role", userId: member.id, role: member.role === "admin" ? "member" : "admin",
        })}>{member.role === "admin" ? "Снять роль администратора" : "Назначить администратором"}</button>}
        {(owner || canManage && member.role === "member") && (
          <button type="button" disabled={pending} onClick={() => void run({ kind: "remove", userId: member.id })}>
            Исключить
          </button>
        )}
      </>
    );
  }

  return (
    <details className="group-members">
      <summary>Участники ({members.length})</summary>
      <ul aria-label="Участники группы">{members.map((member) => (
        <li key={member.id}>
          <span><Avatar id={member.avatarAttachmentId} name={member.displayName} />{userLabel(member)} · {roleLabels[member.role]}</span>
          {member.id !== userId && <PresenceLabel status={presence[member.id]} />}
          <div className="group-buttons">{controls(member)}</div>
        </li>
      ))}</ul>
      {canManage && (atLimit ? <p role="status">В группе может быть не больше 100 участников.</p>
        : <GroupUserPicker excluded={excluded} disabled={pending}
          choose={(user) => void run({ kind: "add", userId: user.id })} />)}
      {error && <p role="alert">{error}</p>}
      {actor && <button type="button" disabled={pending} onClick={() => void run({ kind: "leave" })}>Покинуть группу</button>}
    </details>
  );
}
