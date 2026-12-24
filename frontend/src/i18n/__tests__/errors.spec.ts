import { expect, it, vi } from 'vitest'
import { responseErrorMessage } from '../errors'

// errors.spec.ts verifies that release diagnostics use the administrator's
// interface language without overriding unrelated server messages.

vi.mock('../index', () => ({ getLocale: () => 'zh-Hans' }))

it.each(['/admin/system/update', '/admin/system/rollback'])(
  'localizes release failures for %s',
  (path) => {
    const message = (reason: string, status = 502) =>
      responseErrorMessage(path, reason, status, 'Server message')

    expect(message('RELEASE_ASSET_URL_REJECTED')).toContain('不受信任')
    expect(message('RELEASE_ASSET_DOWNLOAD_FAILED')).toContain('网络连接')
    expect(message('RELEASE_ASSET_CHECKSUM_FAILED')).toContain('校验失败')
    expect(message('RELEASE_ASSET_STAGING_FAILED', 500)).toContain('写入权限')
    expect(message('RELEASE_ASSET_STORAGE_FAILED', 500)).toContain('磁盘')
    expect(message('RELEASE_ASSET_ARCHIVE_INVALID')).toContain('更新包无效')
    expect(message('RELEASE_INFO_UNAVAILABLE')).toContain('无法确认最新版本')
    expect(message('RELEASE_CONTAINER_MANAGED', 409)).toContain('更换镜像')
    expect(message('UNRELATED')).toBe('Server message')
  },
)
