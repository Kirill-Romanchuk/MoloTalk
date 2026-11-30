export const passwordRules = ["F_Pwd_1", "F_Pwd_2", "F_Pwd_3"] as const;
export type PasswordRule = (typeof passwordRules)[number];

export const passwordSpecialCharacters = "!@#$%^&*()_+-=[]{};:'\"|,.<>/?";

export const passwordMessages: Record<PasswordRule, string> = {
  F_Pwd_1: "Длина пароля должна быть от 6 до 64 символов.",
  F_Pwd_2: `Допустимы латинские буквы, цифры и символы ${passwordSpecialCharacters}`,
  F_Pwd_3: "Добавьте заглавную и строчную латинские буквы, цифру и специальный символ.",
};

export function checkPassword(password: string): PasswordRule[] {
  const characters = Array.from(password);
  const rules: PasswordRule[] = [];
  const isSpecial = (character: string) => passwordSpecialCharacters.includes(character);

  if (characters.length < 6 || characters.length > 64) {
    rules.push("F_Pwd_1");
  }
  if (characters.some((character) => !/[A-Za-z0-9]/.test(character) && !isSpecial(character))) {
    rules.push("F_Pwd_2");
  }
  if (!/[A-Z]/.test(password) || !/[a-z]/.test(password) || !/[0-9]/.test(password)
    || !characters.some(isSpecial)) {
    rules.push("F_Pwd_3");
  }
  return rules;
}
