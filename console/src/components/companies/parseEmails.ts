const EMAIL = /^[^\s@]+@[^\s@]+\.[^\s@]+$/

/** The emails of the text, one per line or separated by commas, semicolons or spaces, each once. */
export function parseEmails(text: string): { emails: string[]; invalid: string[] } {
  const seen = new Set<string>()
  const emails: string[] = []
  const invalid: string[] = []
  for (const entry of text.split(/[\s,;]+/)) {
    const value = entry.trim()
    if (!value) continue
    const key = value.toLowerCase()
    if (seen.has(key)) continue
    seen.add(key)
    if (EMAIL.test(value)) emails.push(value)
    else invalid.push(value)
  }
  return { emails, invalid }
}
