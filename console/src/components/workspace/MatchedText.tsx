import { matchRange } from './workspaceSearch'

/** A name or an ID, the part that matches the search marked. */
export function MatchedText({ text, query }: { text: string; query: string }) {
  const range = matchRange(text, query)
  if (!range) return text
  return (
    <>
      {text.slice(0, range[0])}
      <mark className="rounded-xs bg-primary-100 p-0 text-primary-700">{text.slice(range[0], range[1])}</mark>
      {text.slice(range[1])}
    </>
  )
}
