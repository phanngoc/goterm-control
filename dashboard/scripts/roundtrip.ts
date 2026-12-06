// Markdown round-trip check for the chat and wiki editors.
//
//   npm run test:roundtrip
//
// For every sample: parse it into the editor's document and serialize it
// back, then render BOTH the original and the result with the reader's
// pipeline (react-markdown + remark-gfm + callouts) and require identical
// HTML. Identical HTML means nothing a reader sees was lost, even where the
// serializer picked a different spelling (`*x*` → `_x_`). Each result must
// also be stable: serializing it a second time changes nothing.
//
// jsdom stands in for the browser; it must be installed before tiptap loads.
import { JSDOM } from 'jsdom'

const dom = new JSDOM('<!doctype html><html><body></body></html>', { pretendToBeVisual: true })
const g = globalThis as any
for (const k of ['window', 'document', 'navigator', 'Node', 'HTMLElement', 'Element', 'DOMParser', 'MutationObserver', 'getComputedStyle', 'requestAnimationFrame', 'cancelAnimationFrame', 'Range', 'Selection', 'Text', 'Document', 'DocumentFragment', 'XMLSerializer', 'KeyboardEvent', 'MouseEvent', 'Event', 'CustomEvent', 'ClipboardEvent', 'DOMRect']) {
  try {
    if (!(k in g) || k === 'navigator') Object.defineProperty(g, k, { value: (dom.window as any)[k], configurable: true, writable: true })
  } catch { /* already defined by node */ }
}
g.document.createRange ??= () => ({})

async function main() {
  const { throughEditor, sameRendering, roundTripsCleanly } = await import('../src/editor/lossless')
  const serialize = throughEditor

  const chat: [string, string][] = [
    ['inline marks', 'plain **bold** and _italic_ and ~~strike~~ and `code` and [a link](https://example.com/a?b=1&c=2)'],
    ['nested marks', '**bold with _italic inside_ and `code`**'],
    ['mention', '@bomclaw2 xem giúp mình file này, cc @ngoc-p'],
    ['mention with underscores', 'ping @my_agent and snake_case_word and 2*3*4'],
    ['bullets', '- one\n- two\n  - nested\n- three'],
    ['numbered', '1. first\n2. second\n3. third'],
    ['task list', '- [ ] todo\n- [x] done'],
    ['quote', '> quoted line\n> second line\n\nafter'],
    ['code block with lang', '```ts\nconst a: number = 1\nif (a < 2 && b > 1) { run() }\n```'],
    ['code block no lang', '```\nplain *not bold* _text_\n```'],
    ['hard break', 'line one  \nline two'],
    ['paragraphs', 'first paragraph\n\nsecond paragraph'],
    ['vietnamese', 'Chào **bạn**, việc này đã xong: `go test ./...` chạy ổn.'],
    ['literal special chars', 'price is 5 * 3 = 15 and a_b_c, <not html>, 1 < 2'],
    ['list then code', '- step one\n- step two\n\n```bash\nnpm run build\n```'],
    ['empty', ''],
    ['record link', 'xem [Acme](/admin/business/rec_abc123) và [Deal · Acme](/admin/business/rec_x9)'],
    ['automation record line', '📇 [Deal · Acme](/admin/business/rec_x) · `rec_x`'],
    ['html-looking text', 'a < b and 1 &amp; 2 and `<div>` in code and \\<div> escaped'],
    ['backslashes', 'path C:\\Users\\bob and a \\* star'],
    ['windows-ish and brackets', 'array[0] and [not a link] and [a](b)'],
    ['underscore edges', '_start and end_ and a _ b'],
  ]
  const wiki: [string, string][] = [
    ['headings', '# Title\n\n## Section\n\ntext\n\n### Sub\n\n#### Deep\n\nmore'],
    ['table', '| a | b |\n| --- | --- |\n| 1 | 2 |\n| **x** | `y` |'],
    ['table alignment-free with pipes', '| cmd | note |\n| --- | --- |\n| `a \\| b` | pipe in code |'],
    ['callouts', '> [!NOTE]\n> Remember this.\n\n> [!WARNING]\n> Careful with **that**.\n\n> [!TIP]\n> first paragraph\n>\n> second paragraph'],
    ['plain quote stays a quote', '> just a quote\n> two lines'],
    ['task list', '- [x] shipped\n- [ ] testing\n  - [ ] nested item'],
    ['code with language', '## Install\n\n```bash\nnpm install && npm run build\n```\n\n```go\nfunc main() {}\n```'],
    ['rule', 'above\n\n---\n\nbelow'],
    ['link and inline', 'See [docs](https://example.com) for `config.yaml` and ~~old~~ **new** _things_.'],
    ['ordered nested', '1. one\n   1. one-a\n   2. one-b\n2. two'],
    ['blank lines between blocks', 'para\n\n\n\n## H\n\n\ntext'],
    ['code block last', 'text\n\n```js\nlet a = 1\n\n\nlet b = 2\n```'],
    ['table last', 'intro\n\n| a | b |\n| - | - |\n| 1 | 2 |'],
    ['mermaid diagram', '## Luồng\n\n```mermaid\nflowchart LR\n  A[Bắt đầu] --> B{Điều kiện?}\n  B -- Có --> C\n```'],
    ['wiki links', 'Xem [[docs/kien-truc]] và [[plans/x.md|kế hoạch]] trước.'],
    ['agent style report', '# Báo cáo\n\n**Tóm tắt:** xong 3/5 việc.\n\n| Việc | Trạng thái |\n| --- | --- |\n| build | ✅ |\n| test | ❌ |\n\n- Chi tiết 1\n- Chi tiết 2\n\n> [!IMPORTANT]\n> Cần review trước khi merge.\n\n```json\n{"ok": true}\n```'],
  ]

  let bad = 0
  const run = (profile: 'chat' | 'wiki', cases: [string, string][]) => {
    for (const [name, md] of cases) {
      let out = ''
      let problem = ''
      try {
        out = serialize(profile, md)
        const again = serialize(profile, out)
        if (!sameRendering(md, out)) problem = 'rendered HTML differs'
        else if (again !== out) problem = 'not stable on second pass'
      } catch (e) { problem = 'threw: ' + (e as Error).message }
      if (problem) bad++
      console.log(`${problem ? 'FAIL' : 'ok  '} [${profile}] ${name}${problem ? ' — ' + problem : ''}`)
      if (problem || process.env.SHOW) {
        console.log('  in : ' + JSON.stringify(md))
        console.log('  out: ' + JSON.stringify(out))
      }
    }
  }
  run('chat', chat)
  run('wiki', wiki)
  // The mention text must come back byte for byte: the server parses it.
  for (const s of ['@bomclaw2 hi', 'ping @my_agent now', 'a @x-y_z b']) {
    const out = serialize('chat', s)
    const ok = out === s
    if (!ok) bad++
    console.log(`${ok ? 'ok  ' : 'FAIL'} [chat] mention verbatim ${JSON.stringify(s)} -> ${JSON.stringify(out)}`)
  }
  // Raw HTML has no place in the schema: the check must notice, so the wiki
  // opens such a page in the raw editor instead of dropping the tags.
  for (const [name, md, want] of [
    ['raw html is flagged lossy', 'text <div class="x">raw</div> more', false],
    ['html block is flagged lossy', '<details>\n<summary>more</summary>\n\nhidden text\n</details>', false],
    ['footnote text survives verbatim', 'text[^1]\n\n[^1]: the note', true],
    ['ordinary page is clean', '# T\n\n- a\n- b\n\n| x | y |\n| - | - |\n| 1 | 2 |', true],
  ] as [string, string, boolean][]) {
    const got = roundTripsCleanly(md)
    if (got !== want) bad++
    console.log(`${got === want ? 'ok  ' : 'FAIL'} [check] ${name}`)
  }
  console.log(bad ? `\n${bad} failing` : '\nall round trips preserved')
  process.exit(bad ? 1 : 0)
}
main()
