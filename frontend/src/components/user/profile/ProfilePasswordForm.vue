<template>
  <div :class="props.embedded ? 'space-y-4' : 'card'">
    <div v-if="!props.embedded" class="border-b border-gray-100 px-6 py-4 dark:border-dark-700">
      <h2 class="text-lg font-medium text-gray-900 dark:text-white">
        {{ t('profile.changePassword') }}
      </h2>
    </div>
    <div :class="props.embedded ? '' : 'px-6 py-6'">
      <form @submit.prevent="handleChangePassword" class="space-y-4">
        <div v-if="props.embedded">
          <p class="text-sm font-semibold text-gray-900 dark:text-white">
            {{ t('profile.changePassword') }}
          </p>
        </div>
        <div>
          <label for="old_password" class="input-label">
            {{ t('profile.currentPassword') }}
          </label>
          <input
            id="old_password"
            v-model="form.old_password"
            type="password"
            required
            autocomplete="current-password"
            class="input"
          />
        </div>

        <div>
          <label for="new_password" class="input-label">
            {{ t('profile.newPassword') }}
          </label>
          <input
            id="new_password"
            v-model="form.new_password"
            type="password"
            required
            autocomplete="new-password"
            class="input"
            :placeholder="t('profile.passwordHint')"
          />
        </div>

        <div>
          <label for="confirm_password" class="input-label">
            {{ t('profile.confirmNewPassword') }}
          </label>
          <input
            id="confirm_password"
            v-model="form.confirm_password"
            type="password"
            required
            autocomplete="new-password"
            class="input"
          />
        </div>

        <div class="flex justify-end">
          <button type="submit" :disabled="loading" class="btn btn-primary">
            {{ loading ? t('profile.changingPassword') : t('profile.changePasswordButton') }}
          </button>
        </div>
      </form>
    </div>
  </div>
</template>

<script setup lang="ts">
import { ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { useAppStore } from '@/stores/app'
import { userAPI } from '@/api/user'

// ProfilePasswordForm.vue submits authenticated password changes from the profile security
// section. Local checks require matching replacement fields and the minimum password length
// before the API receives current and new passwords; successful submission clears the
// sensitive form values.

// Translations and app notifications supply password-change feedback, while the embedded
// prop lets the parent own surrounding card framing.
const { t } = useI18n()
const appStore = useAppStore()
const props = withDefaults(
  defineProps<{
    embedded?: boolean // Parent supplies card framing.
  }>(),
  {
    embedded: false,
  },
)

// loading tracks the change request, and form retains current password, replacement
// password, and confirmation until a successful update clears them.
const loading = ref(false)
const form = ref({
  old_password: '', // Current account password.
  new_password: '', // Requested replacement password.
  confirm_password: '', // Local replacement confirmation.
})

// handleChangePassword validates matching replacement fields and an eight-character minimum
// before submitting the current and new passwords. Successful requests clear every password
// field; failures report the server detail and retain the entered values for correction.
const handleChangePassword = async () => {
  if (form.value.new_password !== form.value.confirm_password) {
    appStore.showError(t('profile.passwordsNotMatch'))
    return
  }

  if (form.value.new_password.length < 8) {
    appStore.showError(t('profile.passwordTooShort'))
    return
  }

  loading.value = true
  try {
    await userAPI.changePassword(form.value.old_password, form.value.new_password)
    form.value = { old_password: '', new_password: '', confirm_password: '' }
    appStore.showSuccess(t('profile.passwordChangeSuccess'))
  } catch (error: any) {
    appStore.showError(error.response?.data?.detail || t('profile.passwordChangeFailed'))
  } finally {
    loading.value = false
  }
}
</script>
