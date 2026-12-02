import type { PasswordRule } from "./passwordPolicy";

export type AuthErrorReason =
  | "username_taken"
  | "email_taken"
  | "invalid_username"
  | "invalid_email"
  | "invalid_input"
  | "invalid_password"
  | "invalid_display_name"
  | "invalid_avatar"
  | "incorrect_current_password"
  | "same_password"
  | "password_confirmation_mismatch"
  | "login_limited"
  | "session_unavailable"
  | "unauthenticated"
  | "unavailable";

export class AuthError extends Error {
  constructor(readonly reason: AuthErrorReason, readonly rules: readonly PasswordRule[] = []) {
    super(reason);
    this.name = "AuthError";
  }
}
