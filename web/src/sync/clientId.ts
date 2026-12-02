export function newClientId(): string {
  const alphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ";
  let entropy = 0n;
  for (const byte of crypto.getRandomValues(new Uint8Array(10))) {
    entropy = (entropy << 8n) | BigInt(byte);
  }
  let value = BigInt(Date.now()) << 80n | entropy;
  let id = "";
  for (let index = 0; index < 26; index += 1) {
    id = alphabet[Number(value & 31n)] + id;
    value >>= 5n;
  }
  return id;
}
