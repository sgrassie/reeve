import assert from 'node:assert/strict'
import { test } from 'node:test'
import { parseInline, parseMarkdown } from '../src/markdown.ts'

const text = value => ({ kind: 'text', text: value })

test('parses emphasis, strong, strikethrough and inline code', () => {
  assert.deepEqual(parseInline('a **bold** and *em* or _em_ ~~gone~~ `x*y*`'), [
    text('a '),
    { kind: 'strong', children: [text('bold')] },
    text(' and '),
    { kind: 'em', children: [text('em')] },
    text(' or '),
    { kind: 'em', children: [text('em')] },
    text(' '),
    { kind: 'del', children: [text('gone')] },
    text(' '),
    { kind: 'code', text: 'x*y*' },
  ])
})

test('nests emphasis inside strong and leaves unmatched markers as text', () => {
  assert.deepEqual(parseInline('**a *b* c**'), [
    { kind: 'strong', children: [text('a '), { kind: 'em', children: [text('b')] }, text(' c')] },
  ])
  assert.deepEqual(parseInline('2 * 3 and **open'), [text('2 * 3 and **open')])
  assert.deepEqual(parseInline('snake_case_name'), [text('snake_case_name')])
})

test('keeps only safe link targets', () => {
  assert.deepEqual(parseInline('[docs](https://example.com/a_b) [mail](mailto:a@b.c)'), [
    { kind: 'link', href: 'https://example.com/a_b', children: [text('docs')] },
    text(' '),
    { kind: 'link', href: 'mailto:a@b.c', children: [text('mail')] },
  ])
  assert.deepEqual(parseInline('[x](javascript:alert(1))'), [text('x')])
})

test('treats backslash escapes and hard breaks', () => {
  assert.deepEqual(parseInline('\\*not em\\*'), [text('*not em*')])
  assert.deepEqual(parseInline('line one  \nline two'), [text('line one'), { kind: 'break' }, text('line two')])
  assert.deepEqual(parseInline('soft\nwrap'), [text('soft\nwrap')])
})

test('parses headings, paragraphs and horizontal rules', () => {
  assert.deepEqual(parseMarkdown('# Title\n\nFirst para\ncontinues.\n\n---\n### Small ###'), [
    { kind: 'heading', level: 1, children: [text('Title')] },
    { kind: 'paragraph', children: [text('First para\ncontinues.')] },
    { kind: 'rule' },
    { kind: 'heading', level: 3, children: [text('Small')] },
  ])
  assert.deepEqual(parseMarkdown('#notaheading'), [{ kind: 'paragraph', children: [text('#notaheading')] }])
})

test('parses bullet and ordered lists with nesting', () => {
  assert.deepEqual(parseMarkdown('- one\n- two\n  - nested\n* three'), [
    {
      kind: 'list', ordered: false, start: 1, items: [
        [{ kind: 'paragraph', children: [text('one')] }],
        [
          { kind: 'paragraph', children: [text('two')] },
          { kind: 'list', ordered: false, start: 1, items: [[{ kind: 'paragraph', children: [text('nested')] }]] },
        ],
        [{ kind: 'paragraph', children: [text('three')] }],
      ],
    },
  ])
  assert.deepEqual(parseMarkdown('3. a\n4) b'), [
    {
      kind: 'list', ordered: true, start: 3, items: [
        [{ kind: 'paragraph', children: [text('a')] }],
        [{ kind: 'paragraph', children: [text('b')] }],
      ],
    },
  ])
})

test('parses task list items', () => {
  assert.deepEqual(parseMarkdown('- [x] done\n- [ ] todo'), [
    {
      kind: 'list', ordered: false, start: 1, items: [
        [{ kind: 'paragraph', checked: true, children: [text('done')] }],
        [{ kind: 'paragraph', checked: false, children: [text('todo')] }],
      ],
    },
  ])
})

test('parses blockquotes recursively', () => {
  assert.deepEqual(parseMarkdown('> quoted **bold**\n> - item'), [
    {
      kind: 'quote', children: [
        { kind: 'paragraph', children: [text('quoted '), { kind: 'strong', children: [text('bold')] }] },
        { kind: 'list', ordered: false, start: 1, items: [[{ kind: 'paragraph', children: [text('item')] }]] },
      ],
    },
  ])
})

test('parses pipe tables with alignment', () => {
  assert.deepEqual(parseMarkdown('| File | Lines |\n|:-----|------:|\n| `a.go` | 10 |\n| b.go | 2 |'), [
    {
      kind: 'table',
      align: ['left', 'right'],
      header: [[text('File')], [text('Lines')]],
      rows: [
        [[{ kind: 'code', text: 'a.go' }], [text('10')]],
        [[text('b.go')], [text('2')]],
      ],
    },
  ])
})

test('does not interpret HTML', () => {
  assert.deepEqual(parseMarkdown('<script>alert(1)</script>'), [
    { kind: 'paragraph', children: [text('<script>alert(1)</script>')] },
  ])
})

test('parses bold italic triple delimiters and trailing nested emphasis', () => {
  const boldItalic = [{ kind: 'strong', children: [{ kind: 'em', children: [text('bold italic')] }] }]
  assert.deepEqual(parseInline('***bold italic***'), boldItalic)
  assert.deepEqual(parseInline('___bold italic___'), boldItalic)
  assert.deepEqual(parseInline('**a *b***'), [
    { kind: 'strong', children: [text('a '), { kind: 'em', children: [text('b')] }] },
  ])
  assert.deepEqual(parseInline('*a **b***'), [
    { kind: 'em', children: [text('a '), { kind: 'strong', children: [text('b')] }] },
  ])
})

test('never nests links', () => {
  assert.deepEqual(parseInline('[outer [inner](https://a.com)](https://b.com)'), [
    { kind: 'link', href: 'https://b.com', children: [text('outer [inner](https://a.com)')] },
  ])
})

test('accepts a link title', () => {
  assert.deepEqual(parseInline('[docs](https://example.com "Docs") and [b](https://b.com \'B\')'), [
    { kind: 'link', href: 'https://example.com', children: [text('docs')] },
    text(' and '),
    { kind: 'link', href: 'https://b.com', children: [text('b')] },
  ])
  assert.deepEqual(parseInline('[x](https://a.com b)'), [text('[x](https://a.com b)')])
})

test('a table may follow a paragraph line directly', () => {
  const blocks = parseMarkdown('Summary:\n| File | Lines |\n|---|---|\n| a.go | 10 |')
  assert.equal(blocks.length, 2)
  assert.deepEqual(blocks[0], { kind: 'paragraph', children: [text('Summary:')] })
  assert.equal(blocks[1].kind, 'table')
  assert.deepEqual(blocks[1].rows, [[[text('a.go')], [text('10')]]])
})

test('table cells keep pipes inside multi-backtick code spans', () => {
  const [table] = parseMarkdown('| a | b |\n|---|---|\n| ``x | y`` | c |')
  assert.deepEqual(table.rows, [[[{ kind: 'code', text: 'x | y' }], [text('c')]]])
})
