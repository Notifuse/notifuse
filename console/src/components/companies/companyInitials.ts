// The words an initial is not taken from: short lowercase particles (du, de, des, of, the, von…).
const PARTICLE = /^\p{Ll}{1,3}$/u

/** A company's initials: the first letters of its first two words, or two letters of a single one. */
export function companyInitials(name: string): string {
  const words = name
    .split(/[\s&.,/+-]+/)
    .filter((word) => /^[\p{L}\p{N}]/u.test(word))
    .filter((word) => !PARTICLE.test(word))
  if (words.length === 0) return '?'
  const letters = (word: string) => Array.from(word)
  const initials =
    words.length === 1 ? letters(words[0]).slice(0, 2).join('') : letters(words[0])[0] + letters(words[1])[0]
  return initials.toLocaleUpperCase()
}
