import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'

import TeamView from '../TeamView.vue'

// TeamView.spec.ts checks owner onboarding and independent inline settings updates.

// Team API and onboarding spies capture the owner actions without changing server state.
const {
  currentTeam,
  getMembers,
  getInvitations,
  getTeamKeys,
  startTeamGuide,
  rename,
  updateDefaultMemberLimits,
} = vi.hoisted(() => ({
  currentTeam: vi.fn(),
  getMembers: vi.fn(),
  getInvitations: vi.fn(),
  getTeamKeys: vi.fn(),
  startTeamGuide: vi.fn(),
  rename: vi.fn(),
  updateDefaultMemberLimits: vi.fn(),
}))

vi.mock('@/api/team', () => ({
  teamAPI: {
    current: currentTeam,
    members: getMembers,
    invitations: getInvitations,
    keys: getTeamKeys,
    rename,
    updateDefaultMemberLimits,
  },
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError: vi.fn(),
    showSuccess: vi.fn(),
  }),
}))

vi.mock('@/stores/onboarding', () => ({
  useOnboardingStore: () => ({ startTeamGuide }),
}))

vi.mock('@/composables/useBalanceDisplay', () => ({
  useBalanceDisplay: () => ({
    balanceUnitSymbol: '$',
    hasCustomBalanceIcon: false,
  }),
}))

vi.mock('vue-router', () => ({
  useRoute: () => ({ query: {} }),
  useRouter: () => ({ replace: vi.fn() }),
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({ t: (key: string) => key }),
  }
})

// owner and teamContext describe an active team with unlimited member windows.
const owner = {
  id: 1,
  team_id: 1,
  user_id: 1,
  email: 'owner@example.com',
  username: 'owner',
  role: 'owner',
  daily_limit_usd: 0,
  weekly_limit_usd: 0,
  monthly_limit_usd: 0,
  daily_usage_usd: 0,
  weekly_usage_usd: 0,
  monthly_usage_usd: 0,
  joined_at: '2026-07-29T00:00:00Z',
  last_active_at: null,
}

const teamContext = {
  team: {
    id: 1,
    name: 'Test team',
    status: 'active',
    member_limit: 10,
    default_daily_limit_usd: 0,
    default_weekly_limit_usd: 0,
    default_monthly_limit_usd: 0,
    member_count: 0,
    created_at: '2026-07-29T00:00:00Z',
    updated_at: '2026-07-29T00:00:00Z',
  },
  membership: owner,
  owner,
}

// Layout stubs render their slots so the mounted production team page owns the entry actions exercised by these tests.
const AppLayoutStub = {
  template: '<div><slot /></div>',
}

// mountTeamView renders the production team page with slot-preserving layout and inert
// dialog substitutes. It settles initial context and list requests before returning the
// wrapper for tab navigation.
const mountTeamView = async () => {
  const wrapper = mount(TeamView, {
    global: {
      stubs: {
        AppLayout: AppLayoutStub,
        BaseDialog: true,
        ConfirmDialog: true,
        Icon: true,
        TeamInvitationDialog: true,
        TotpStepUpDialog: true,
        BalanceAmount: true,
        BalanceIcon: true,
      },
    },
  })
  await flushPromises()
  return wrapper
}

describe('TeamView', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    currentTeam.mockResolvedValue(teamContext)
    getMembers.mockResolvedValue([owner])
    getInvitations.mockResolvedValue([])
    getTeamKeys.mockResolvedValue([])
  })

  // Saving a name must leave unsaved limits editable, including after a failed limit update.
  it('在设置页直接修改名称和限额，分别保存并保留失败的草稿', async () => {
    const renamed = { ...teamContext, team: { ...teamContext.team, name: 'New team' } }
    const limits = {
      default_daily_limit_usd: 1.25,
      default_weekly_limit_usd: 0,
      default_monthly_limit_usd: 50,
    }
    rename.mockResolvedValueOnce(renamed)
    updateDefaultMemberLimits
      .mockRejectedValueOnce(new Error('Update failed'))
      .mockResolvedValueOnce({ ...renamed, team: { ...renamed.team, ...limits } })

    const wrapper = await mountTeamView()
    await wrapper.get('[data-tour="team-settings-tab"]').trigger('click')
    const [nameForm, limitsForm] = wrapper.findAll('form')
    const name = nameForm.get('input')
    const [daily, weekly, monthly] = limitsForm.findAll('input')
    const saveName = nameForm.get('button')
    const saveLimits = limitsForm.get('button')
    expect(name.element.value).toBe(teamContext.team.name)
    expect(saveName.element.disabled).toBe(true)
    expect(saveLimits.element.disabled).toBe(true)

    await name.setValue(' New team ')
    expect(saveName.element.disabled).toBe(false)
    expect(saveLimits.element.disabled).toBe(true)
    await daily.setValue('1.25')
    await monthly.setValue('50')
    await nameForm.trigger('submit')
    await flushPromises()
    expect(rename).toHaveBeenCalledWith('New team')
    expect(updateDefaultMemberLimits).not.toHaveBeenCalled()
    expect(saveName.element.disabled).toBe(true)
    expect(saveLimits.element.disabled).toBe(false)

    await limitsForm.trigger('submit')
    await flushPromises()
    expect(updateDefaultMemberLimits).toHaveBeenCalledWith(limits)
    expect([daily, weekly, monthly].map((field) => field.element.value)).toEqual([
      '1.25',
      '0',
      '50',
    ])
    expect(saveLimits.element.disabled).toBe(false)
    await limitsForm.trigger('submit')
    await flushPromises()
    expect(updateDefaultMemberLimits).toHaveBeenCalledTimes(2)
    expect(saveLimits.element.disabled).toBe(true)
    wrapper.unmount()
  })

  // An owner starts onboarding while viewing keys or settings. The parameterized test
  // protects restoration of overview anchors and the owner/team context passed to the guide
  // controller.
  it.each(['team.keys', 'team.settings'])('从%s页签启动时先恢复概览页', async (tabLabel) => {
    const wrapper = await mountTeamView()
    const tab = wrapper.findAll('nav button').find((button) => button.text() === tabLabel)
    expect(tab).toBeDefined()

    await tab!.trigger('click')
    expect(wrapper.find('[data-tour="team-members"]').exists()).toBe(false)

    const guideButton = wrapper
      .findAll('button')
      .find((button) => button.text().includes('team.guideButton'))
    expect(guideButton).toBeDefined()
    await guideButton!.trigger('click')

    expect(wrapper.find('[data-tour="team-members"]').exists()).toBe(true)
    expect(startTeamGuide).toHaveBeenCalledWith({ isOwner: true, hasTeam: true })
    wrapper.unmount()
  })
})
