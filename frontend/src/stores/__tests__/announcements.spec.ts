import { beforeEach, describe, expect, it, vi } from 'vitest'
import { createPinia, setActivePinia } from 'pinia'
import { useAnnouncementStore } from '@/stores/announcements'

// announcements.spec.ts verifies announcement fetch admission and retention of the full
// visible list. The API double records ordinary and forced request arguments. A list
// larger than the popup window protects the complete visible catalog used by other
// announcement surfaces.

// mockList records the announcement API's visibility and force arguments while each test
// controls the returned visible list.
const mockList = vi.fn()

vi.mock('@/api/announcements', () => ({
  announcementsAPI: {
    list: (...args: unknown[]) => mockList(...args),
    markRead: vi.fn(),
  },
}))

describe('useAnnouncementStore', () => {
  beforeEach(() => {
    setActivePinia(createPinia())
    vi.clearAllMocks()
    mockList.mockResolvedValue([])
  })

  // An ordinary announcement fetch is followed immediately by a forced fetch. The second
  // request bypasses admission throttling and forwards force to the API cache controls.
  it('强制刷新时同时绕过请求节流和浏览器缓存', async () => {
    const store = useAnnouncementStore()

    await store.fetchAnnouncements()
    await store.fetchAnnouncements(true)

    expect(mockList).toHaveBeenNthCalledWith(1, false, false)
    expect(mockList).toHaveBeenNthCalledWith(2, false, true)
  })

  // The announcement endpoint returns more records than the popup candidate limit. The
  // store retains the complete visible list so consumers can sort and count all
  // announcements.
  it('保留完整可见公告列表供不同界面独立排序', async () => {
    const store = useAnnouncementStore()
    mockList.mockResolvedValue(
      Array.from({ length: 25 }, (_, index) => ({
        id: index + 1,
        title: `公告 ${index + 1}`,
        content: `内容 ${index + 1}`,
        notify_mode: 'silent',
        created_at: '2026-08-01T12:00:00Z',
        updated_at: '2026-08-01T12:00:00Z',
      })),
    )

    await store.fetchAnnouncements()

    expect(store.announcements).toHaveLength(25)
  })

  // Calling reset while announcementsAPI.list is in flight increments generation so
  // the late response cannot populate announcements or enqueue popups for the next user.
  it('ignores in-flight list response after reset', async () => {
    let resolveList!: (value: unknown[]) => void
    mockList.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          resolveList = resolve
        }),
    )
    const store = useAnnouncementStore()
    const pending = store.fetchAnnouncements(true)

    store.reset()
    resolveList([
      {
        id: 99,
        title: 'Stale popup',
        content: 'Old user',
        notify_mode: 'popup',
        read_at: null,
      },
    ])
    await pending

    expect(store.announcements).toEqual([])
    expect(store.currentPopup).toBeNull()
    expect(store.loading).toBe(false)
  })
})
