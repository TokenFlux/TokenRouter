import DOMPurify from 'dompurify'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { marked } from 'marked'
import {
  renderAnnouncementHtml,
  summarizeAnnouncement,
  summarizeAnnouncementRecord,
} from '../announcementDisplay'

// announcementDisplay.spec.ts checks the announcement content conversions shared by
// the header list, the dashboard timeline, and the detail article. The cases call the
// module directly with Markdown input and compare the returned HTML or summary text,
// including when the shared parser defaults differ from the announcement options.

describe('announcementDisplay', () => {
  afterEach(() => {
    vi.restoreAllMocks()
  })

  // The shared parser defaults ignore single newlines, as they do before any view
  // changes them, and the content carries a script tag. The rendered announcement
  // must still keep the line break and must not contain the script.
  it('keeps single line breaks and removes scripts whatever the shared parser defaults', () => {
    marked.setOptions({ breaks: false })

    const html = renderAnnouncementHtml('Line one\nLine two<script>window.__xss = true</script>')

    expect(html).toContain('Line one<br>Line two')
    expect(html).not.toContain('<script')
  })

  // Content opens with a heading and a table before its first paragraph, and another
  // announcement holds only a table. The summary must be the first prose paragraph,
  // and table-only content must produce an empty summary.
  it('summarizes the first prose paragraph and returns nothing for table-only content', () => {
    const table = '| Size | Price |\n| --- | --- |\n| 1K | 2 credits |'

    expect(summarizeAnnouncement(`## Pricing\n\n${table}\n\nPrices change tonight.`)).toBe(
      'Prices change tonight.',
    )
    expect(summarizeAnnouncement(table)).toBe('')
  })

  // The first paragraph spans two lines in English, in Chinese, and in Chinese ending
  // with a number. Words separated by the break must stay apart, while two Chinese
  // lines must join without the space that Chinese text does not use.
  it('joins the lines of a paragraph with a space except between CJK characters', () => {
    expect(summarizeAnnouncement('Prices change\ntonight.')).toBe('Prices change tonight.')
    expect(summarizeAnnouncement('价格今晚调整。\n请提前迁移。')).toBe('价格今晚调整。请提前迁移。')
    expect(summarizeAnnouncement('可能出现 429\n建议切换分组')).toBe('可能出现 429 建议切换分组')
  })

  // Repeated summary reads for unchanged announcement revisions reuse the sanitized
  // plain-text cache, while updated timestamps or edited Markdown recompute fresh text.
  it('memoizes sanitized summaries by announcement identity and revision fields', () => {
    const sanitizeSpy = vi.spyOn(DOMPurify, 'sanitize')
    const base = {
      id: 401,
      title: 'Gateway maintenance',
      content: 'Window opens tonight.<script>window.__xss = 1</script>',
      updated_at: '2026-11-29T10:00:00Z',
    }

    expect(summarizeAnnouncementRecord(base)).toBe('Window opens tonight.')
    expect(sanitizeSpy).toHaveBeenCalledTimes(1)

    expect(summarizeAnnouncementRecord({ ...base })).toBe('Window opens tonight.')
    expect(sanitizeSpy).toHaveBeenCalledTimes(1)

    expect(
      summarizeAnnouncementRecord({
        ...base,
        content: 'Window extended by 30 minutes.',
        updated_at: '2026-11-29T11:00:00Z',
      }),
    ).toBe('Window extended by 30 minutes.')
    expect(sanitizeSpy).toHaveBeenCalledTimes(2)

    expect(
      summarizeAnnouncementRecord({
        id: 402,
        title: 'A',
        content: 'B\u0000C',
        updated_at: '2026-11-29T12:00:00Z',
      }),
    ).toBe('BC')
    expect(
      summarizeAnnouncementRecord({
        id: 402,
        title: 'A\u0000B',
        content: 'C',
        updated_at: '2026-11-29T12:00:00Z',
      }),
    ).toBe('C')
  })
})
