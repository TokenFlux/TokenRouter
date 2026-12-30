import { useAuthStore } from '@/stores/auth'
import { canAdmin } from '@/utils/adminAccess'

// useAdminPermission.ts reads the live session on each check, including after
// a refresh replaces the role union while a page is still mounted.
export function useAdminPermission() {
  const auth = useAuthStore()
  return (id: string) => auth.isAdmin || canAdmin(auth.user, id)
}
