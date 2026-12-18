export type ChatTextBlock =
  | { kind: 'text'; text: string }
  | { kind: 'code'; text: string; language: string }

// Fences may be indented by up to three spaces. A closing fence must use
// the same character and be at least as long as its opening fence.
export function splitChatText(input: string): ChatTextBlock[] {
  const lines = input.replace(/\r\n?/g, '\n').split('\n')
  const blocks: ChatTextBlock[] = []
  let prose: string[] = []
  let code: string[] = []
  let fence: { marker: string; length: number; indent: number; language: string } | undefined

  function flushProse(beforeFence: boolean) {
    if (blocks.at(-1)?.kind === 'code') {
      while (prose.length && /^[ \t]*$/.test(prose[0])) prose.shift()
    }
    if (beforeFence) {
      while (prose.length && /^[ \t]*$/.test(prose[prose.length - 1])) prose.pop()
    }
    if (prose.length) blocks.push({ kind: 'text', text: prose.join('\n') })
    prose = []
  }

  function flushCode() {
    if (!fence) return
    blocks.push({ kind: 'code', text: code.join('\n'), language: fence.language })
    code = []
    fence = undefined
  }

  for (const line of lines) {
    if (fence) {
      const close = /^ {0,3}(`+|~+)[ \t]*$/.exec(line)
      if (close && close[1][0] === fence.marker && close[1].length >= fence.length) {
        flushCode()
      } else {
        const spaces = /^ */.exec(line)![0].length
        code.push(line.slice(Math.min(spaces, fence.indent)))
      }
      continue
    }
    const open = /^( {0,3})(`{3,}|~{3,})(.*)$/.exec(line)
    if (open && !(open[2][0] === '`' && open[3].includes('`'))) {
      flushProse(true)
      fence = {
        marker: open[2][0], length: open[2].length, indent: open[1].length,
        language: open[3].trim().split(/\s+/)[0] || '',
      }
    } else {
      prose.push(line)
    }
  }
  // Show an unfinished fence as code while the response is streaming.
  if (fence) flushCode()
  else flushProse(false)
  return blocks
}

export function diffLineKind(line: string): string {
  if (line.startsWith('@@')) return 'hunk'
  if (line.startsWith('+') && !line.startsWith('+++')) return 'added'
  if (line.startsWith('-') && !line.startsWith('---')) return 'removed'
  return ''
}

export function diffLinesWithKinds(text: string): { line: string; kind: string }[] {
  const rawLines = text.match(/[^\n]*\n|[^\n]+$/g) || []
  let inHunk = false
  return rawLines.map(line => {
    if (line.startsWith('diff --git ')) {
      inHunk = false
      return { line, kind: '' }
    }
    if (line.startsWith('@@')) {
      inHunk = true
      return { line, kind: 'hunk' }
    }
    if (inHunk && line.startsWith('+')) return { line, kind: 'added' }
    if (inHunk && line.startsWith('-')) return { line, kind: 'removed' }
    return { line, kind: diffLineKind(line) }
  })
}
