export const passwordRules = ["F_Pwd_1", "F_Pwd_2", "F_Pwd_3"] as const;
export type PasswordRule = (typeof passwordRules)[number];

export const passwordSpecialCharacters = "!@#$%^&*()_+-=[]{};:'\"|,.<>/?";

export function checkRegistrationPassword(password: string): PasswordRule[] {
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
