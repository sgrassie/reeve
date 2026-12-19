// A small, dependency-free Markdown parser for agent output.
//
// It produces a typed tree that Vue renders with ordinary elements and text
// interpolation, so raw HTML in agent output is always shown as text and never
// interpreted. Fenced code is split out beforehand by splitChatText.

export type MdInline =
  | { kind: 'text'; text: string }
  | { kind: 'code'; text: string }
  | { kind: 'strong' | 'em' | 'del'; children: MdInline[] }
  | { kind: 'link'; href: string; children: MdInline[] }
  | { kind: 'break' }

export type MdAlign = 'left' | 'right' | 'center' | ''

export type MdBlock =
  | { kind: 'paragraph'; children: MdInline[]; checked?: boolean }
  | { kind: 'heading'; level: number; children: MdInline[] }
  | { kind: 'rule' }
  | { kind: 'quote'; children: MdBlock[] }
  | { kind: 'list'; ordered: boolean; start: number; items: MdBlock[][] }
  | { kind: 'table'; align: MdAlign[]; header: MdInline[][]; rows: MdInline[][][] }

const SAFE_LINK = /^(https?:|mailto:)/i
const ESCAPABLE = /[\\`*_{}[\]()#+\-.!|~<>"']/

// ---------------------------------------------------------------- inline

export function parseInline(input: string): MdInline[] {
  const out: MdInline[] = []
  let buffer = ''
  const flush = () => {
    if (buffer) push(out, { kind: 'text', text: buffer })
    buffer = ''
  }

  let i = 0
  while (i < input.length) {
    const ch = input[i]

    if (ch === '\\' && i + 1 < input.length) {
      if (input[i + 1] === '\n') {
        flush()
        out.push({ kind: 'break' })
        i += 2
        continue
      }
      if (ESCAPABLE.test(input[i + 1])) {
        buffer += input[i + 1]
        i += 2
        continue
      }
    }

    if (ch === '\n') {
      const trailing = /( {2,})$/.exec(buffer)
      if (trailing) {
        buffer = buffer.slice(0, -trailing[1].length)
        flush()
        out.push({ kind: 'break' })
      } else {
        buffer += ch
      }
      i++
      continue
    }

    if (ch === '`') {
      const span = codeSpan(input, i)
      if (span) {
        flush()
        out.push({ kind: 'code', text: span.text })
        i = span.end
        continue
      }
      // An unmatched backtick run is literal text.
      const run = /^`+/.exec(input.slice(i))![0]
      buffer += run
      i += run.length
      continue
    }

    if (ch === '[') {
      const link = linkAt(input, i)
      if (link) {
        flush()
        const children = parseInline(link.label)
        if (SAFE_LINK.test(link.href)) out.push({ kind: 'link', href: link.href, children })
        else for (const child of children) push(out, child)
        i = link.end
        continue
      }
    }

    const delimited = delimitedAt(input, i)
    if (delimited) {
      flush()
      out.push({ kind: delimited.kind, children: parseInline(delimited.inner) })
      i = delimited.end
      continue
    }

    buffer += ch
    i++
  }
  flush()
  return out
}

function push(list: MdInline[], node: MdInline) {
  const last = list.at(-1)
  if (node.kind === 'text' && last?.kind === 'text') last.text += node.text
  else list.push(node)
}

function codeSpan(input: string, start: number): { text: string; end: number } | undefined {
  const run = /^`+/.exec(input.slice(start))![0]
  let search = start + run.length
  while (search < input.length) {
    const close = input.indexOf(run, search)
    if (close < 0) return undefined
    const after = close + run.length
    if (input[after] === '`' || input[close - 1] === '`') {
      search = after
      while (input[search] === '`') search++
      continue
    }
    let text = input.slice(start + run.length, close).replace(/\n/g, ' ')
    if (/^ .*[^ ].* $/.test(text) || /^ [^ ] $/.test(text)) text = text.slice(1, -1)
    return { text, end: after }
  }
  return undefined
}

function linkAt(input: string, start: number): { label: string; href: string; end: number } | undefined {
  let depth = 0
  let close = -1
  for (let j = start; j < input.length; j++) {
    const c = input[j]
    if (c === '\\') { j++; continue }
    if (c === '[') depth++
    else if (c === ']' && --depth === 0) { close = j; break }
  }
  if (close < 0 || input[close + 1] !== '(') return undefined
  depth = 0
  for (let j = close + 1; j < input.length; j++) {
    const c = input[j]
    if (c === '\n' || (c === ' ' && depth === 1)) return undefined
    if (c === '(') depth++
    else if (c === ')' && --depth === 0) {
      return { label: input.slice(start + 1, close), href: input.slice(close + 2, j), end: j + 1 }
    }
  }
  return undefined
}

type DelimitedKind = 'strong' | 'em' | 'del'

function delimitedAt(input: string, start: number): { kind: DelimitedKind; inner: string; end: number } | undefined {
  const ch = input[start]
  let delim: string
  let kind: DelimitedKind
  if (ch === '~' && input[start + 1] === '~') { delim = '~~'; kind = 'del' }
  else if ((ch === '*' || ch === '_') && input[start + 1] === ch) { delim = ch + ch; kind = 'strong' }
  else if (ch === '*' || ch === '_') { delim = ch; kind = 'em' }
  else return undefined

  const afterOpen = input[start + delim.length]
  if (afterOpen === undefined || /\s/.test(afterOpen)) return undefined
  // Underscores inside words (snake_case) are never emphasis.
  if (ch === '_' && start > 0 && /[\p{L}\p{N}]/u.test(input[start - 1])) return undefined

  let j = start + delim.length
  while (j < input.length) {
    if (input[j] === '\\') { j += 2; continue }
    if (input[j] === '`') {
      const span = codeSpan(input, j)
      if (span) { j = span.end; continue }
    }
    if (input.startsWith(delim, j)) {
      // A single delimiter must not match half of a double one.
      if (delim.length === 1 && input[j + 1] === ch) {
        j += 2
        while (input[j] === ch) j++
        continue
      }
      const before = input[j - 1]
      const after = input[j + delim.length]
      const closes = j > start + delim.length && !/\s/.test(before) &&
        !(ch === '_' && after !== undefined && /[\p{L}\p{N}]/u.test(after))
      if (closes) return { kind, inner: input.slice(start + delim.length, j), end: j + delim.length }
      j += delim.length
      continue
    }
    j++
  }
  return undefined
}

// ---------------------------------------------------------------- blocks

const BLANK = /^[ \t]*$/
const HEADING = /^ {0,3}(#{1,6})(?:[ \t]+(.*))?$/
const RULE = /^ {0,3}([-*_])(?:[ \t]*\1){2,}[ \t]*$/
const QUOTE = /^ {0,3}> ?/
const LIST_ITEM = /^( *)([-*+]|\d{1,9}[.)])(?:([ \t]+)(.*))?$/
const TABLE_DELIMITER = /^ {0,3}\|?[ \t]*:?-+:?[ \t]*(\|[ \t]*:?-+:?[ \t]*)*\|?[ \t]*$/

export function parseMarkdown(input: string): MdBlock[] {
  return parseBlocks(input.replace(/\r\n?/g, '\n').split('\n'))
}

function parseBlocks(lines: string[]): MdBlock[] {
  const blocks: MdBlock[] = []
  let i = 0
  while (i < lines.length) {
    const line = lines[i]
    if (BLANK.test(line)) { i++; continue }

    const heading = HEADING.exec(line)
    if (heading) {
      const content = (heading[2] ?? '').replace(/(?:^|[ \t]+)#+[ \t]*$/, '').trim()
      blocks.push({ kind: 'heading', level: heading[1].length, children: parseInline(content) })
      i++
      continue
    }

    if (RULE.test(line)) {
      blocks.push({ kind: 'rule' })
      i++
      continue
    }

    if (QUOTE.test(line)) {
      const quoted: string[] = []
      while (i < lines.length && QUOTE.test(lines[i])) quoted.push(lines[i++].replace(QUOTE, ''))
      blocks.push({ kind: 'quote', children: parseBlocks(quoted) })
      continue
    }

    if (LIST_ITEM.test(line)) {
      i = parseList(lines, i, blocks)
      continue
    }

    if (line.includes('|') && i + 1 < lines.length && TABLE_DELIMITER.test(lines[i + 1])) {
      const table = parseTable(lines, i)
      if (table) {
        blocks.push(table.block)
        i = table.end
        continue
      }
    }

    const paragraph: string[] = []
    while (i < lines.length && !BLANK.test(lines[i]) && (paragraph.length === 0 || !interrupts(lines[i]))) {
      paragraph.push(lines[i++].replace(/^[ \t]+/, ''))
    }
    blocks.push({ kind: 'paragraph', children: parseInline(paragraph.join('\n').replace(/[ \t]+$/, '')) })
  }
  return blocks
}

function interrupts(line: string): boolean {
  return HEADING.test(line) || RULE.test(line) || QUOTE.test(line) || LIST_ITEM.test(line)
}

function parseList(lines: string[], start: number, blocks: MdBlock[]): number {
  const first = LIST_ITEM.exec(lines[start])!
  const ordered = /\d/.test(first[2])
  const baseIndent = first[1].length
  const items: MdBlock[][] = []
  let i = start

  while (i < lines.length) {
    const marker = LIST_ITEM.exec(lines[i])
    if (!marker || /\d/.test(marker[2]) !== ordered || marker[1].length < baseIndent || RULE.test(lines[i])) break
    const gap = marker[3] ?? ' '
    const contentIndent = marker[1].length + marker[2].length + (gap.length > 4 ? 1 : gap.length)
    let content = marker[4] ?? ''
    let checked: boolean | undefined
    const task = /^\[([ xX])\][ \t]+/.exec(content)
    if (task) {
      checked = task[1] !== ' '
      content = content.slice(task[0].length)
    }
    const itemLines = [content]
    i++
    while (i < lines.length) {
      const next = lines[i]
      if (BLANK.test(next)) {
        // A blank line continues the item only when indented content follows.
        let k = i
        while (k < lines.length && BLANK.test(lines[k])) k++
        if (k < lines.length && indentOf(lines[k]) >= contentIndent) {
          itemLines.push(...lines.slice(i, k).map(() => ''))
          i = k
          continue
        }
        break
      }
      if (indentOf(next) >= contentIndent) {
        itemLines.push(next.slice(contentIndent))
        i++
        continue
      }
      if (LIST_ITEM.test(next) || interrupts(next)) break
      // Lazy paragraph continuation.
      if (BLANK.test(itemLines.at(-1)!)) break
      itemLines.push(next.trim())
      i++
    }
    const children = parseBlocks(itemLines)
    if (checked !== undefined && children[0]?.kind === 'paragraph') children[0].checked = checked
    items.push(children)
    while (i < lines.length && BLANK.test(lines[i])) {
      const k = i + 1
      if (k < lines.length && LIST_ITEM.test(lines[k]) && indentOf(lines[k]) === baseIndent) i = k
      else break
    }
  }

  blocks.push({ kind: 'list', ordered, start: ordered ? parseInt(first[2], 10) : 1, items })
  return i
}

function indentOf(line: string): number {
  return /^ */.exec(line)![0].length
}

function splitRow(line: string): string[] {
  let row = line.trim()
  if (row.startsWith('|')) row = row.slice(1)
  if (row.endsWith('|') && !row.endsWith('\\|')) row = row.slice(0, -1)
  const cells: string[] = []
  let cell = ''
  let inCode = false
  for (let j = 0; j < row.length; j++) {
    const c = row[j]
    if (c === '\\' && row[j + 1] === '|') { cell += '|'; j++; continue }
    if (c === '`') inCode = !inCode
    if (c === '|' && !inCode) { cells.push(cell.trim()); cell = ''; continue }
    cell += c
  }
  cells.push(cell.trim())
  return cells
}

function parseTable(lines: string[], start: number): { block: MdBlock; end: number } | undefined {
  const header = splitRow(lines[start])
  const align = splitRow(lines[start + 1]).map((spec): MdAlign => {
    const left = spec.startsWith(':')
    const right = spec.endsWith(':')
    return left && right ? 'center' : right ? 'right' : left ? 'left' : ''
  })
  if (header.length !== align.length) return undefined
  const rows: MdInline[][][] = []
  let i = start + 2
  while (i < lines.length && !BLANK.test(lines[i]) && lines[i].includes('|')) {
    const cells = splitRow(lines[i++])
    rows.push(header.map((_, column) => parseInline(cells[column] ?? '')))
  }
  return {
    block: { kind: 'table', align, header: header.map(cell => parseInline(cell)), rows },
    end: i,
  }
}
