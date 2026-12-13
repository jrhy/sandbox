// Item inference shared by the page (imported as /items.js) and the sidecar's
// /items routes. Plain JS so Bun and the browser run the same code.

// A definition is an ID that leads a line or list item, e.g. "**F3:**", "- R2.", "P1 -".
// A parenthesized refinement marker may sit between the ID and its delimiter,
// e.g. "**F3 (refined):**" — the format the README documents.
export const ID = '[A-Z]{1,3}\\d+(?:\\.\\d+)?'
const REFINED_MARK = '(?:\\((?:refin|clarif|extend|updat|revis|amend)[a-z]*\\))'
const DEF = new RegExp(`^\\s*(?:[-*]\\s+|\\d+\\.\\s+)?\\**(${ID})\\**\\s*(?:${REFINED_MARK})?\\s*[:.)\\-–]`, 'gm')
// G1: an ID reused for a new topic starts a new generation of its prefix, so a
// mention resolves to its own list rather than to every list that used the ID.
const REFINED = new RegExp(`\\b(refin|clarif|extend|updat|revis|amend)`, 'i')
const normalize = text => text.replace(/[*_`]/g, '').replace(/\s+/g, ' ').trim().toLowerCase()

export function createItemIndex() {
  const defs = {}        // id -> [{rowIdx, text, gen}]
  const genStarts = {}   // prefix -> row indexes where a new generation begins
  const prefixOf = id => id.match(/^[A-Z]+/)[0]
  const genAt = (prefix, i) => (genStarts[prefix] || []).filter(r => r <= i).length

  function index(row, i) {
    if (row.role === 'tool') return
    const found = []
    for (const line of row.text.split('\n')) {
      DEF.lastIndex = 0
      const m = DEF.exec(line)
      if (m) found.push({ id: m[1], text: line.trim() })
    }
    // G1a: a fresh "X1" (not marked as a refinement) restarts X's numbering.
    for (const { id, text } of found) {
      const prefix = prefixOf(id)
      const isRestart = id === prefix + '1' && !REFINED.test(text)
      const hasEarlier = Object.keys(defs).some(k => prefixOf(k) === prefix && defs[k].some(d => d.rowIdx < i))
      if (isRestart && hasEarlier && !(genStarts[prefix] || []).includes(i)) (genStarts[prefix] ??= []).push(i)
    }
    for (const { id, text } of found) (defs[id] ??= []).push({ rowIdx: i, text, gen: genAt(prefixOf(id), i) })
  }

  // Latest version of an ID at or before the row that mentions it.
  // G1b/G1c: versions of an ID within the generation current at row i.
  function versionsUpTo(id, i) {
    const gen = genAt(prefixOf(id), i)
    // A restated definition (a recap repeating the item) adds nothing to the hover.
    const seen = new Set()
    return (defs[id] || []).filter(d => {
      if (d.rowIdx > i || d.gen !== gen) return false
      const key = normalize(d.text)
      if (seen.has(key)) return false
      seen.add(key)
      return true
    })
  }

  const olderGenerations = (id, i) => {
    const gen = genAt(prefixOf(id), i)
    return new Set((defs[id] || []).filter(d => d.rowIdx <= i && d.gen < gen).map(d => d.gen)).size
  }

  // Every known ID, and every version of one regardless of position or generation.
  const ids = () => Object.keys(defs)
  const all = id => defs[id] ?? []

  return { defs, index, versionsUpTo, olderGenerations, ids, all }
}
